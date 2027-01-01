package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/presence"
	"github.com/sandeepbollavaram/vortex/internal/userdir"
)

// At-PC confirmation (internal/presence): the credential file and the
// enrollment-code file sit in the data directory, inside the protected
// boundary (D18), next to the API keys.

func presencePaths(keyStorePath string) (store, code string) {
	dir := filepath.Dir(keyStorePath)
	return filepath.Join(dir, "presence.json"), filepath.Join(dir, "presence-enroll.json")
}

// dataKeyStorePath is where the API key store lives, as openAPIKeyStore
// resolves it, without opening it.
func dataKeyStorePath() string {
	if p := os.Getenv("GUBERN_APIKEY_STORE"); p != "" {
		return p
	}
	return filepath.Join(userdir.App(userdir.Cache()), "apikeys.json")
}

// startPresence wires at-PC confirmation when the config turns it on. It
// needs the audit log: every enrollment, revocation and confirmation is
// recorded, and refused when it can't be.
func startPresence(ctx context.Context, cfg config.Presence, keyStorePath string, auditLog *audit.Log, apiSrv *api.Server, log *slog.Logger) error {
	if !cfg.Enabled {
		return nil
	}
	if auditLog == nil {
		return errors.New("at-PC confirmation needs the audit log, which isn't open")
	}
	_, portS, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portS)
	if err != nil {
		return err
	}
	storePath, codePath := presencePaths(keyStorePath)
	svc, err := presence.New(presence.Config{
		Port:                port,
		StorePath:           storePath,
		CodePath:            codePath,
		AllowBackupEligible: cfg.AllowBackupEligible,
		Audit: func(actor, action, resource string, detail map[string]any) error {
			return auditLog.Append(context.Background(), actor, action, resource, detail)
		},
	})
	if err != nil {
		return err
	}
	// Bind first, so a port already in use is a start failure (refused,
	// fail closed) rather than requests nobody can confirm.
	bound, err := svc.Bind(cfg.Listen)
	if err != nil {
		return err
	}
	apiSrv.SetPresence(svc)
	go func() {
		if err := svc.Serve(ctx, bound, log); err != nil {
			log.Error("at-PC confirmation listener stopped; privileged at-PC operations can't be confirmed", "err", err)
		}
	}()
	log.Warn("at-PC confirmation is ON: audit-key rotation needs a Windows Hello confirmation on " + svc.Origin())
	return nil
}

func newPresenceCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "presence",
		Short: "At-PC confirmation with Windows Hello (WebAuthn): enrollment codes and credentials",
	}
	var recovery bool
	code := &cobra.Command{
		Use:   "enroll-code",
		Short: "Issue a one-time code to enroll an authenticator (or, with --recover, replace all of them)",
		Long: "Prints a one-time enrollment code, valid for 10 minutes. Start the enrollment in the\n" +
			"dashboard (Settings, Advanced, At-PC confirmation) and type the code on the confirmation\n" +
			"page. Only this computer's user can issue a code; an API key alone can't.\n\n" +
			"--recover is for a lost or broken authenticator: the new one replaces every earlier\n" +
			"credential, which are revoked. The enrollment is recorded in the audit log.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// A recovery code replaces every credential, so it is only issued
			// to a person at a console (review finding 2): not to a script,
			// a pipe or an agent's command. This raises the bar; a program
			// running as this user can still write the code file itself
			// (doc 36 §7.2).
			if recovery {
				if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
					return errors.New("presence: a recovery code is issued only in an interactive terminal")
				}
			}
			_, codePath := presencePaths(dataKeyStorePath())
			v, err := presence.IssueEnrollCode(codePath, recovery, time.Now())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if recovery {
				_, _ = fmt.Fprintln(out, "RECOVERY code: enrolling with it revokes every existing authenticator.")
			}
			_, _ = fmt.Fprintf(out, "Enrollment code (valid 10 minutes, single use): %s\n", v)
			_, _ = fmt.Fprintln(out, "Type it on the confirmation page the dashboard opens. Don't share it.")
			return nil
		},
	}
	code.Flags().BoolVar(&recovery, "recover", false, "replace every enrolled authenticator (lost or broken device)")
	list := &cobra.Command{
		Use:   "list",
		Short: "List enrolled authenticators",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			storePath, _ := presencePaths(dataKeyStorePath())
			st, err := presence.OpenStore(storePath)
			if err != nil {
				return err
			}
			owner := st.Owner()
			out := cmd.OutOrStdout()
			if owner == "" {
				_, _ = fmt.Fprintln(out, "No authenticator enrolled.")
				return nil
			}
			_, _ = fmt.Fprintf(out, "Owner: %s\n", owner)
			for _, c := range st.Credentials(owner) {
				state := "active"
				if c.RevokedAt != nil {
					state = "revoked " + c.RevokedAt.Format(time.RFC3339) + " (" + c.RevokedWhy + ")"
				}
				_, _ = fmt.Fprintf(out, "  %s  %-16s enrolled %s by %s, backup-eligible=%v, %s\n",
					c.ID, c.Label, c.EnrolledAt.Format(time.RFC3339), c.EnrolledBy, c.BackupEligible, state)
			}
			return nil
		},
	}
	c.AddCommand(code, list)
	return c
}
