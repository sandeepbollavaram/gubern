package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/messaging"
)

// localModelsBackend manages the local model server's models (E5a stage 2).
// Pulling (a download and an install) and removing always ask a person: a
// request opens a HIGH-risk approval bound to the exact model name and
// server, and only that approval runs it, once, after its audit record is
// written (D19), like an approved git push.
type localModelsBackend struct {
	gw        *messaging.AIGateway
	approvals *approvals.Service
	audit     *audit.Log
	log       *slog.Logger
	// stopped reports the emergency stop: an approved change waits while it
	// is on, its approval left unused (tenth E3 review, R10-5; an approval
	// can be decided on another node, where this node's stop isn't seen).
	stopped func() bool
}

const (
	toolOllamaPull   = "ollama_pull"
	toolOllamaRemove = "ollama_remove"
)

func (b localModelsBackend) List(ctx context.Context) (any, string, error) {
	ms, err := b.gw.LocalModels(ctx)
	return ms, b.gw.LocalServer(), err
}

// Request opens the approval for pulling (remove=false) or removing name.
func (b localModelsBackend) Request(ctx context.Context, name, session string, remove bool) (string, error) {
	if !messaging.ValidLocalModelName(name) {
		return "", messaging.ErrBadModelName
	}
	server := b.gw.LocalServer()
	if server == "" {
		return "", messaging.ErrNoLocalServer
	}
	act := localModelAction(name, server, remove, b.gw.ModelSettings().Offline)
	a, err := b.approvals.Create(ctx, approvals.CreateRequest{SessionID: session, Risk: "HIGH RISK", Action: act})
	if err != nil {
		return "", err
	}
	go b.awaitAndRun(a, name, server, remove)
	return a.ID, nil
}

// localModelAction is the approval card: what will happen, where, and that
// a pull downloads from the internet even under strict offline.
func localModelAction(name, server string, remove, offline bool) approvals.Action {
	if remove {
		return approvals.Action{Tool: toolOllamaRemove, Params: map[string]any{"model": name, "server": server},
			Description: fmt.Sprintf("Remove the local model %s from %s", name, server),
			Preview:     fmt.Sprintf("Model: %s\nServer: %s\nThe model's files are deleted from this computer.", name, server)}
	}
	note := "The local server downloads it from its registry on the internet."
	if offline {
		note += " Strict offline is on: it limits Gubern's model calls, not this download, which the local server makes itself."
	}
	return approvals.Action{Tool: toolOllamaPull, Params: map[string]any{"model": name, "server": server},
		Description: fmt.Sprintf("Download and install the local model %s on %s", name, server),
		Preview:     fmt.Sprintf("Model: %s\nServer: %s\n%s\nIt can take gigabytes of disk.", name, server, note)}
}

func (b localModelsBackend) awaitAndRun(a approvals.Approval, name, server string, remove bool) {
	wctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt.Add(time.Minute))
	defer cancel()
	done, err := b.approvals.Wait(wctx, a.ID)
	if err != nil || done.Status != approvals.Approved {
		return
	}
	b.run(done, name, server, remove)
}

// run acts on an approved request exactly once: the approval must still
// bind this exact action, its audit record is written first, and the
// approval is claimed before anything runs.
func (b localModelsBackend) run(a approvals.Approval, name, server string, remove bool) {
	ctx := context.Background()
	if approvals.HashAction(localModelAction(name, server, remove, false)) != a.ActionHash &&
		approvals.HashAction(localModelAction(name, server, remove, true)) != a.ActionHash {
		b.log.Error("local model action not run: it isn't the approved one", "approval", a.ID)
		return
	}
	if b.stopped != nil && b.stopped() {
		b.log.Warn("local model action not run: the emergency stop is on", "approval", a.ID)
		return
	}
	verb := map[bool]string{false: "pull", true: "remove"}[remove]
	detail := map[string]any{"model": name, "server": server, "approval": a.ID}
	if b.audit != nil {
		if err := b.audit.Append(ctx, a.DecidedBy, "models.local."+verb+".intent", "model:"+name, detail); err != nil {
			b.log.Error("local model action not run: its audit record could not be written", "approval", a.ID, "err", err)
			return
		}
	}
	if _, err := b.approvals.Consume(ctx, a.ID, "models-local:"+a.ID); err != nil {
		b.log.Warn("local model action not run: its approval was already used", "approval", a.ID)
		return
	}
	var err error
	if remove {
		err = b.gw.RemoveLocal(ctx, name)
	} else {
		err = b.gw.PullLocal(ctx, name)
	}
	action := "models.local." + verb + "ed"
	if remove {
		action = "models.local.removed"
	}
	if err != nil {
		action = "models.local." + verb + "_failed"
		detail["error"] = err.Error()
		b.log.Warn("local model action failed after approval", "model", name, "err", err)
	}
	if b.audit != nil {
		_ = b.audit.Append(ctx, a.DecidedBy, action, "model:"+name, detail)
	}
}
