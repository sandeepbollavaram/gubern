package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autoapprove"
	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/identity"
	"github.com/sandeepbollavaram/vortex/internal/messaging"
	"github.com/sandeepbollavaram/vortex/internal/userdir"
)

// approvalsStorePath is the approval database beside the key and identity
// stores.
func approvalsStorePath(keyStorePath string) string {
	return filepath.Join(filepath.Dir(keyStorePath), "approvals.db")
}

// approvalTTL is the approval lifetime: GUBERN_APPROVAL_TTL (a Go duration
// between 10s and 24h), else 15 minutes.
func approvalTTL(log *slog.Logger) time.Duration {
	v := strings.TrimSpace(os.Getenv("GUBERN_APPROVAL_TTL"))
	if v == "" {
		return approvals.DefaultTTL
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Second || d > 24*time.Hour {
		log.Warn("ignoring GUBERN_APPROVAL_TTL (want a duration from 1s to 24h)", "value", v)
		return approvals.DefaultTTL
	}
	return d
}

// openApprovalService opens the persistent approval service with the
// identity-aware authorizer and mirrors every lifecycle event into the
// HMAC-chained audit log.
func openApprovalService(keyStorePath string, ids *identity.Store, auditLog *audit.Log, log *slog.Logger, clustered bool) (*approvals.Service, error) {
	opts := approvals.Options{
		Clustered:  clustered,
		TTL:        approvalTTL(log),
		Authorizer: approvalAuthorizer(ids, envTrue("GUBERN_REQUIRE_LINKED_APPROVERS")),
	}
	if auditLog != nil {
		opts.Audit = func(action string, a approvals.Approval) {
			actor := a.DecidedBy
			if actor == "" {
				actor = "agent"
			}
			_ = auditLog.Append(context.Background(), actor, action, "approval:"+a.ID, map[string]any{
				"session": a.SessionID, "tool": a.Tool, "risk": a.Risk, "action_hash": a.ActionHash,
				"status": string(a.Status), "via": a.DecidedVia, "reason": a.Reason,
			})
		}
	}
	svc, cancelled, err := approvals.Open(approvalsStorePath(keyStorePath), opts)
	if err != nil {
		return nil, err
	}
	if cancelled > 0 {
		log.Warn("approvals left pending by the previous run were cancelled; their actions did not run", "count", cancelled)
	}
	return svc, nil
}

// approvalAuthorizer decides who may decide an approval (design:
// docs/design/approval-service.md §4):
//
//   - API clients (dashboard, mobile, TUI) decide as their authenticated
//     principal, which must be a person holding approvals:decide on the
//     approval's session;
//   - a channel user linked to a principal decides as that principal, under
//     the same rule; a revoked link is refused;
//   - a channel user not linked yet is accepted on the channel's own
//     allow-list, unless GUBERN_REQUIRE_LINKED_APPROVERS is set. Pairing
//     (milestone F) creates the links.
func approvalAuthorizer(ids *identity.Store, requireLinked bool) approvals.Authorizer {
	check := func(a approvals.Approval, pid string) error {
		sub, err := ids.Subject(pid)
		if err != nil {
			return fmt.Errorf("%w: unknown principal", approvals.ErrForbidden)
		}
		owner, err := ids.Owner("session", a.SessionID)
		if err != nil {
			return fmt.Errorf("%w: ownership unavailable", approvals.ErrForbidden)
		}
		d := authz.Decide(sub, authz.ApprovalsDecide, &authz.Resource{Kind: "session", ID: a.SessionID, Owner: owner}, time.Now())
		if !d.Allow {
			return fmt.Errorf("%w: %s", approvals.ErrForbidden, d.Reason)
		}
		return nil
	}
	return func(_ context.Context, a approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
		switch d.Channel {
		case "api", "dashboard", "mobile", "tui":
			if d.PrincipalID == "" {
				return d, fmt.Errorf("%w: no principal", approvals.ErrForbidden)
			}
			return d, check(a, d.PrincipalID)
		case "emergency-stop":
			// The emergency stop (R3 G-17) rejects pending approvals as the
			// person who started it, under the rule that person faces.
			if d.PrincipalID == "" {
				return d, fmt.Errorf("%w: emergency stop without a principal", approvals.ErrForbidden)
			}
			return d, check(a, d.PrincipalID)
		case autoapprove.Channel:
			// Auto-approve (D-AUTO1) decides as the person who turned it
			// on, under exactly the rule that person would face: it can
			// never approve what they couldn't.
			if d.PrincipalID == "" {
				return d, fmt.Errorf("%w: auto-approve without an owner", approvals.ErrForbidden)
			}
			return d, check(a, d.PrincipalID)
		case "telegram", "whatsapp", "slack", "discord":
			if d.External == "" {
				return d, fmt.Errorf("%w: no channel identity", approvals.ErrForbidden)
			}
			if p, err := ids.ExternalPrincipal(d.Channel, d.External); err == nil {
				d.PrincipalID = p.ID
				return d, check(a, p.ID)
			}
			if ids.ExternalRevoked(d.Channel, d.External) {
				return d, fmt.Errorf("%w: channel identity revoked", approvals.ErrForbidden)
			}
			if requireLinked {
				return d, fmt.Errorf("%w: channel identity not linked to a person", approvals.ErrForbidden)
			}
			return d, nil
		default:
			return d, fmt.Errorf("%w: channel %q cannot decide", approvals.ErrForbidden, d.Channel)
		}
	}
}

// brokerApprovalFunc is an agents.ApprovalFunc backed by the approval
// service, for callers outside the coordinator (DevOps) that need a decision
// before acting.
func brokerApprovalFunc(svc *approvals.Service, session string) agents.ApprovalFunc {
	return func(ctx context.Context, req agents.ApprovalRequest) bool {
		tool := req.Tool
		if tool == "" {
			tool = "run_command"
		}
		a, err := svc.Create(ctx, approvals.CreateRequest{
			SessionID: session, Risk: req.Risk(), HumanRequired: req.HumanRequired,
			Action: approvals.Action{Tool: tool, Params: req.Params, Command: req.Command, Description: req.Description, Preview: req.Preview},
		})
		if err != nil {
			return false
		}
		final, err := svc.Wait(ctx, a.ID)
		if err != nil || final.Status != approvals.Approved {
			return false
		}
		// Single use, like every other approval path (tenth E3 review,
		// R10-4): the caller acts on this approval once, so it is consumed
		// before the caller is told to go ahead.
		if _, err := svc.Consume(ctx, a.ID, "broker:"+a.ID); err != nil {
			return false
		}
		return true
	}
}

// wireChannelApprovals connects the approval service to Telegram, WhatsApp
// and Slack: approvals are announced there, and their decisions go through
// the runtime's single decision path.
func wireChannelApprovals(svc *approvals.Service, rt *agents.Runtime, m *messagingComponents, log *slog.Logger) *messaging.ChannelApprovals {
	decide := func(ctx context.Context, session, id string, approve bool, d approvals.Decider) (string, error) {
		tr, _, err := rt.DecideApproval(ctx, agents.DecideRequest{SessionID: session, ApprovalID: id, Approve: approve, Decider: d})
		return tr, err
	}
	ca := messaging.NewChannelApprovals(decide)
	if m.telegram != nil {
		ca.WithTelegram(m.telegram, m.tgChat)
	}
	if m.whatsapp != nil {
		ca.WithWhatsApp(m.whatsapp, os.Getenv("GUBERN_WA_DEFAULT_PHONE"))
	}
	if m.slack != nil {
		m.slack.SetApprovals(ca)
	}
	if m.discord != nil {
		ca.WithDiscord(m.discord)
	}
	svc.OnChange(ca.Notify)
	m.approvals = ca
	if m.telegram != nil || m.whatsapp != nil || m.slack != nil || m.discord != nil {
		log.Info("approvals can be decided from messaging channels", "telegram", m.telegram != nil, "whatsapp", m.whatsapp != nil, "slack", m.slack != nil, "discord", m.discord != nil)
	}
	return ca
}

// telegramApproveHook is the /approve and /reject command: a decision by the
// sending Telegram user.
func telegramApproveHook(ca *messaging.ChannelApprovals) func(ctx context.Context, session, id string, from int64, ok bool) (string, bool) {
	return func(ctx context.Context, session, id string, from int64, ok bool) (string, bool) {
		if ca == nil {
			return "Approvals are not available.", true
		}
		return ca.Decide(ctx, "telegram", strconv.FormatInt(from, 10), session, id, ok), true
	}
}

// DecideApproval implements the API's approval decider.
func (a *agentRuntimeAdapter) DecideApproval(ctx context.Context, sessionID, approvalID string, approve bool, actionHash string, d approvals.Decider) (string, approvals.Approval, error) {
	tr, ap, err := a.rt.DecideApproval(ctx, agents.DecideRequest{
		SessionID: sessionID, ApprovalID: approvalID, Approve: approve, ActionHash: actionHash, Decider: d,
	})
	switch {
	case errors.Is(err, agents.ErrNoPendingApproval):
		err = api.ErrNoPendingApproval
	case errors.Is(err, agents.ErrWrongSession):
		err = api.ErrWrongSession
	case errors.Is(err, agents.ErrApprovalUnbound):
		err = api.ErrApprovalUnbound
	case errors.Is(err, agents.ErrHalted):
		err = api.ErrHalted
	}
	return tr, ap, err
}

// autoApprovePath is the auto-approve switch beside the approval database.
func autoApprovePath(keyStorePath string) string {
	return filepath.Join(filepath.Dir(keyStorePath), "auto-approve.json")
}

// autoDecider is the runtime's decision path as auto-approve uses it.
type autoDecider interface {
	DecideApproval(ctx context.Context, req agents.DecideRequest) (string, approvals.Approval, error)
}

// wireAutoApprove decides every new approval "approved" while the owner's
// switch is on (D-AUTO1), through the runtime's single decision path: the
// authorizer checks the owner may decide it, a parked action runs, and the
// audit log records the owner with decided_via "auto". Only the node that
// created an approval decides it.
func wireAutoApprove(svc *approvals.Service, rt autoDecider, sw *autoapprove.Switch, log *slog.Logger) {
	svc.OnChange(func(a approvals.Approval) {
		if a.Status != approvals.Pending || !svc.Mine(a) {
			return
		}
		on, owner := sw.Enabled()
		if !on {
			return
		}
		if a.HumanRequired {
			// The mandatory escalation (G-18) waits for a person; the
			// approval service would refuse an automatic decision anyway.
			log.Info("auto-approve skipped an approval only a person may decide", "approval", a.ID, "tool", a.Tool)
			return
		}
		// Never synchronously: Create is still running its hooks.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			_, done, err := rt.DecideApproval(ctx, agents.DecideRequest{
				ApprovalID: a.ID, Approve: true, ActionHash: a.ActionHash,
				Decider: approvals.Decider{PrincipalID: owner, Channel: autoapprove.Channel},
				Reason:  "auto-approve is on (owner policy)",
			})
			switch {
			case err == nil && done.Status == approvals.Approved:
				sw.Count()
				log.Info("approval auto-approved", "approval", a.ID, "tool", a.Tool, "risk", a.Risk, "owner", owner)
			case errors.Is(err, approvals.ErrNotPending):
				// Someone decided first, or the run ended.
			default:
				// Refused (the owner may not decide this one) or failed: it
				// stays pending for a person.
				log.Warn("auto-approve did not decide; it waits for a person", "approval", a.ID, "err", err)
			}
		}()
	})
}

// protectedSystemFiles are Gubern's own files that ordinary file tools may
// read but never change (decision D18): the active configuration and the
// running executable with its update rollback copy. The config path is
// resolved like the loader does (the default gubern.cue, or the legacy name,
// when no --config was given).
func protectedSystemFiles(configPath string) []string {
	var out, other []string
	if abs, err := filepath.Abs(config.ResolvePath(configPath)); err == nil {
		out = append(out, abs, abs+".bak") // .bak: the maintenance rollback copy
		// With no explicit --config the loader picks between two names in
		// that folder: gubern.cue, else the legacy vortex.cue. The other
		// name is protected too (with its rollback copy), whichever is
		// active now: otherwise an agent could write gubern.cue beside an
		// active vortex.cue and author the configuration the next start
		// loads (third E3 review, R3-2).
		if configPath == "" || configPath == config.DefaultPath {
			for _, name := range []string{config.DefaultPath, config.LegacyPath} {
				if p := filepath.Join(filepath.Dir(abs), name); p != abs {
					other = append(other, p, p+".bak")
				}
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		if r, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = r
		}
		// .bak: the Unix update rollback copy; .old: the Windows update moves
		// the running binary there and may restore it; .new: older updates
		// staged the new binary there. All three could become the binary.
		out = append(out, exe, exe+".bak", exe+".old", exe+".new")
	}
	return append(out, other...)
}

// pcFilesProtected is what PC file access never serves: Gubern's data
// directory (keys, audit log, approvals, identities, these switches) and its
// config and cache directories, under both the current and the pre-rename
// name. Folders named ".secrets" are refused by pcfiles itself.
func pcFilesProtected(keyStorePath string) []string {
	out := []string{filepath.Dir(keyStorePath)}
	bases := []string{userdir.Config(), userdir.Cache()}
	// Also the OS-default per-user locations, from the home folder: when the
	// config or cache dir is redirected (APPDATA, XDG_*), the default ones
	// may still hold another Gubern's keys and audit log.
	if home, err := os.UserHomeDir(); err == nil {
		bases = append(bases,
			filepath.Join(home, "AppData", "Roaming"), filepath.Join(home, "AppData", "Local"), // Windows
			filepath.Join(home, ".config"), filepath.Join(home, ".cache"), // Linux
			filepath.Join(home, "Library", "Application Support"), filepath.Join(home, "Library", "Caches"), // macOS
		)
	}
	for _, base := range bases {
		if base == "" {
			continue
		}
		out = append(out, filepath.Join(base, userdir.Name), filepath.Join(base, userdir.LegacyName))
	}
	return append(out, relocatedStateDirs()...)
}

// relocatedStateDirs is where Gubern's state lives when an environment
// variable moves it out of the per-user folders (docs/configuration.md,
// "Relocate on-disk state"), resolved by the same functions the server uses
// to open it. Without these, a relocated audit log, master key or key store
// is an ordinary file to the agent's tools: readable into the model's
// context and changeable with an ordinary approval (third E3 review, R3-1).
//
// Every entry is a directory, because the read check (pathguard.ReadGuard)
// keeps protected FILES readable (the config and the executable) and denies
// reads only inside protected directories:
//   - state that is a directory (the secret, mTLS and plugin stores, the
//     raft data, the policy folder) is protected as itself, whether or not
//     it exists yet;
//   - state that is a file (the audit log and its rotated keys, the master
//     key, the namespace registry) is protected by the folder that holds
//     it. Gubern writes those files through temporary siblings and keeps
//     the audit keys beside the audit log, so that folder is Gubern's state
//     folder; relocate them to a folder of their own.
//
// A directory-kind path that is actually a file is treated like a file.
// The defaults lie inside the per-user folders listed above; repeating them
// is harmless.
func relocatedStateDirs() []string {
	var out []string
	add := func(p string, isDir bool) {
		if strings.TrimSpace(p) == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		if isDir {
			if st, serr := os.Stat(abs); serr != nil || st.IsDir() {
				out = append(out, abs)
				return
			}
		}
		out = append(out, filepath.Dir(abs))
	}
	add(auditLogPath(), false)
	add(auditKeyFilePath(), false)
	add(masterKeyPath(), false)
	add(namespaceStorePath(), false)
	add(secretStorePath(), true)
	add(mtlsStorePath(), true)
	add(pluginStorePath(), true)
	add(os.Getenv("GUBERN_RAFT_DIR"), true) // the default is in the cache folder
	add(os.Getenv("GUBERN_POLICY_DIR"), true)
	return out
}
