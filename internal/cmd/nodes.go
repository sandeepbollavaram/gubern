package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/nodes"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// Execution nodes (E10 stage 1).

// wireNodes turns execution nodes on when the config says so: the node
// routes, and the node_run tool for runs while a node is enrolled. The
// registry and the grant signing key sit in the data directory beside the
// API keys, inside the protected boundary (D18).
func wireNodes(cfg *config.Config, rt *agents.Runtime, apiSrv *api.Server, keyStorePath string, auditLog *audit.Log, log *slog.Logger) {
	if !cfg.Nodes.Enabled {
		return
	}
	if auditLog == nil {
		log.Error("execution nodes are enabled but need the audit log, which isn't open; they stay off")
		return
	}
	hub, err := nodes.Open(filepath.Dir(keyStorePath), cfg.Cluster.Name, haltFileStopped(emergencyStopPath(keyStorePath)))
	if err != nil {
		log.Error("execution nodes are enabled but can't start; they stay off", "err", err)
		return
	}
	hub.SetRecorder(func(ctx context.Context, action, resource string, detail map[string]any) error {
		return auditLog.Append(ctx, "agent", action, resource, detail)
	})
	apiSrv.SetNodeHub(hub)
	// agents.policy can deny node_run; every call asks a person anyway.
	if slices.Contains(cfg.Agents.Policy.DenyTools, nodes.ToolName) {
		log.Warn("execution nodes are on, but agents.policy denies node_run: no run is offered it")
		return
	}
	rt.Coordinator().SetExternalTools(func() []agents.Tool {
		for _, n := range hub.List() {
			if n.RevokedAt == nil {
				return []agents.Tool{nodes.Tool{Hub: hub}}
			}
		}
		return nil
	})
	log.Warn("execution nodes are ON (nodes.enabled): enrolled machines can run commands a person approves", "nodes", len(hub.List()))
}

func newNodeCommand() *cobra.Command {
	node := &cobra.Command{
		Use:   "node",
		Short: "Run this machine as an execution node (experimental, off unless enabled on the server)",
		Long: `An execution node runs commands that a person approved on your Gubern server.

It connects out to the server, so it needs no open port. It runs each command
inside an isolating sandbox (Linux: bubblewrap; Windows: AppContainer) whose
only writable folder is the workspace you give it, with no network, and stops
its commands on an emergency stop, on revocation, or when it loses the server.`,
	}
	var server, fingerprint, code, state, workspace string
	var deny []string

	join := &cobra.Command{
		Use:   "join",
		Short: "Enrol this machine with a one-time code made at the server's computer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if code == "" {
				code = os.Getenv("GUBERN_NODE_CODE")
			}
			if server == "" || code == "" || state == "" {
				return errors.New("--server, --code (or GUBERN_NODE_CODE) and --state are required")
			}
			if _, err := nodes.LoadState(state); err == nil {
				return fmt.Errorf("%s already holds an enrolled node", state)
			}
			// Checked and made private before the one-time code is spent.
			if err := nodes.PrepareStateDir(state); err != nil {
				return err
			}
			st, err := nodes.Enroll(cmd.Context(), server, fingerprint, code)
			if err != nil {
				return err
			}
			if err := nodes.SaveState(state, st); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Enrolled as %q (%s) in cluster %q.\nRun: gubern node run --state %s --workspace <folder>\n", st.Name, st.NodeID, st.Cluster, state)
			return nil
		},
	}
	join.Flags().StringVar(&server, "server", "", "the server, for example https://192.168.1.10:9443")
	join.Flags().StringVar(&fingerprint, "fingerprint", "", "the server certificate's SHA-256 fingerprint (required for https)")
	join.Flags().StringVar(&code, "code", "", "the one-time enrolment code")
	join.Flags().StringVar(&state, "state", "", "a folder for this node's key and records, outside the workspace")

	run := &cobra.Command{
		Use:   "run",
		Short: "Connect to the server and run approved commands until stopped",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if state == "" || workspace == "" {
				return errors.New("--state and --workspace are required")
			}
			// Required, never auto: a node runs nothing without a fence.
			box, info, err := sandbox.New(sandbox.Config{
				Mode: sandbox.ModeRequired, Network: sandbox.NetworkOff, Windows: "appcontainer", Limits: sandbox.DefaultLimits,
				// The folder grants the sandbox leaves, for the node's owner.
				GrantLog: filepath.Join(state, "appcontainer-grants.log"),
			})
			if err != nil {
				return fmt.Errorf("%w: %v", nodes.ErrNoIsolation, err)
			}
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			agent, err := nodes.NewAgent(nodes.AgentOptions{StateDir: state, Workspace: workspace, Box: box, Info: info, Deny: deny, Log: log})
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log.Info("node connected", "sandbox", info.Adapter, "level", info.Level, "workspace", workspace)
			err = agent.Run(ctx)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	}
	run.Flags().StringVar(&state, "state", "", "the node's state folder (from join)")
	run.Flags().StringVar(&workspace, "workspace", "", "the only folder approved commands may change")
	run.Flags().StringArrayVar(&deny, "deny", nil, "refuse any command containing this text (repeatable)")

	node.AddCommand(join, run)
	return node
}
