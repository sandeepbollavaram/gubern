package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/gitops"
)

// runChangesBackend serves runs' git checkpoints and restores them only
// after an approval.
type runChangesBackend struct {
	approvals *approvals.Service
	audit     *audit.Log
	log       *slog.Logger
	// stopped reports the emergency stop (nil: never stopped). A restore
	// rewrites and removes workspace files, so it never runs while the stop
	// is on (ninth E3 review, R9-3).
	stopped func() bool
	// open says why a folder may not be written any more (nil: always may):
	// its workspace may have been removed since the run, or since the card.
	open func(dir string) error
}

func (b runChangesBackend) List(ctx context.Context, dir, runID string) ([]api.RunCheckpointInfo, error) {
	if dir == "" {
		return nil, nil
	}
	cps, err := agents.ListGitCheckpoints(ctx, dir, runID)
	if err != nil {
		return nil, err
	}
	out := make([]api.RunCheckpointInfo, 0, len(cps))
	for _, c := range cps {
		files := c.Files
		if files == nil {
			files = []string{}
		}
		out = append(out, api.RunCheckpointInfo{Step: c.Step, Commit: c.Commit, Label: c.Label, At: c.At.Format(time.RFC3339), Files: files})
	}
	return out, nil
}

func (b runChangesBackend) Diff(ctx context.Context, dir, runID string, step int) (string, error) {
	return agents.GitCheckpointDiff(ctx, dir, runID, step, 256<<10)
}

func (b runChangesBackend) PrepareRestore(ctx context.Context, dir, runID, sessionID string, step int, _ string, only []string) (string, []string, error) {
	if b.approvals == nil {
		return "", nil, errors.New("restores need the approval service")
	}
	cps, err := agents.ListGitCheckpoints(ctx, dir, runID)
	if err != nil || len(cps) == 0 {
		return "", nil, api.ErrNoCheckpoints
	}
	var target *agents.GitCheckpoint
	files := map[string]bool{}
	for i := range cps {
		if cps[i].Step == step {
			target = &cps[i]
		}
		if target != nil && cps[i].Step > step {
			for _, f := range cps[i].Files {
				if _, path, ok := strings.Cut(f, " "); ok {
					files[path] = true
				}
			}
		}
	}
	if target == nil {
		return "", nil, fmt.Errorf("run %s has no checkpoint %d", runID, step)
	}
	var list []string
	if len(only) > 0 {
		// Undo just these: each must be one the run changed.
		for _, f := range only {
			if !files[f] {
				return "", nil, fmt.Errorf("%s isn't among the run's changes after step %d", f, step)
			}
			list = append(list, f)
		}
	} else {
		for f := range files {
			list = append(list, f)
		}
	}
	sort.Strings(list)
	what := fmt.Sprintf("Undo the run's changes after step %d (%s)", step, target.Label)
	if len(only) > 0 {
		what = fmt.Sprintf("Undo %s (back to step %d)", strings.Join(list, ", "), step)
	}
	a, err := b.approvals.Create(ctx, approvals.CreateRequest{
		SessionID: sessionID,
		Risk:      "HIGH RISK",
		Workspace: dir,
		Action: approvals.Action{
			Tool:        "restore_checkpoint",
			Params:      map[string]any{"run": runID, "step": step, "commit": target.Commit, "files": list},
			Command:     fmt.Sprintf("restore %d file(s) to checkpoint %d of run %s", len(list), step, runID),
			Description: what,
			Preview:     "Files put back as they were at that step (files the run created are removed):\n" + strings.Join(list, "\n"),
		},
	})
	if err != nil {
		return "", nil, err
	}
	go func() {
		wctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt.Add(time.Minute))
		defer cancel()
		done, err := b.approvals.Wait(wctx, a.ID)
		if err != nil || done.Status != approvals.Approved {
			return
		}
		b.restore(done, dir, runID, step, target.Commit, list)
	}()
	return a.ID, list, nil
}

// restore acts on an approved restore exactly once (ninth E3 review, R9-3):
// never during the emergency stop; only once its audit intent is durably
// written (decision D19); and only after the approval is claimed, so it
// can't run twice.
func (b runChangesBackend) restore(a approvals.Approval, dir, runID string, step int, commit string, list []string) {
	ctx := context.Background()
	detail := map[string]any{"step": step, "approval": a.ID, "commit": commit, "files": len(list)}
	if b.stopped != nil && b.stopped() {
		b.log.Warn("checkpoint restore not run: the emergency stop is on", "run", runID, "approval", a.ID)
		return
	}
	if b.open != nil {
		if err := b.open(dir); err != nil {
			b.log.Warn("checkpoint restore not run", "run", runID, "approval", a.ID, "err", err)
			if b.audit != nil {
				detail["error"] = err.Error()
				_ = b.audit.Append(ctx, a.DecidedBy, "run.restore_refused", runID, detail)
			}
			return
		}
	}
	if b.audit != nil {
		if err := b.audit.Append(ctx, a.DecidedBy, "run.restore.intent", runID, detail); err != nil {
			b.log.Error("checkpoint restore not run: its audit record could not be written", "run", runID, "approval", a.ID, "err", err)
			return
		}
	}
	if _, err := b.approvals.Consume(ctx, a.ID, "run-restore:"+a.ID); err != nil {
		b.log.Warn("checkpoint restore not run: its approval was already used", "run", runID, "approval", a.ID, "err", err)
		return
	}
	// Exactly what the card showed: the approved step's commit and file
	// list, never one recomputed now (E3 round 2, R2-9).
	restored, err := agents.RestoreGitCheckpointApproved(ctx, dir, runID, step, commit, list)
	detail["files"] = len(restored)
	action := "run.restored"
	if err != nil {
		action = "run.restore_failed"
		detail["error"] = err.Error()
		b.log.Warn("restoring a checkpoint failed", "run", runID, "step", step, "error", err)
	}
	if b.audit != nil {
		_ = b.audit.Append(ctx, a.DecidedBy, action, runID, detail)
	}
}

// gitPushBackend opens a push approval and pushes once it is approved
// (the Git panel's push; it leaves this machine).
type gitPushBackend struct {
	approvals *approvals.Service
	audit     *audit.Log
	log       *slog.Logger
	// stopped reports the emergency stop. A push leaves the machine, so it
	// never runs while the stop is on, including an approved push recovered
	// at start-up (eighth E3 review, R8-4). The approval stays approved and
	// unused: Recover acts on it after a person releases the stop.
	stopped func() bool
}

func (b gitPushBackend) RequestPush(ctx context.Context, dir, workspace, sessionID, _ string) (string, error) {
	st, err := gitops.Read(ctx, dir)
	if err != nil {
		return "", err
	}
	// The approval binds the full hash of the commit to push (R3): the push
	// below sends exactly that commit, or nothing.
	head, err := gitops.Head(ctx, dir)
	if err != nil {
		return "", err
	}
	plan := pushPlan{dir: dir, workspace: workspace, branch: st.Branch, upstream: st.Upstream, head: head}
	// Where the push goes is shown and bound too (doc 38 §13.21 R14-5).
	if remote, _, ok := strings.Cut(st.Upstream, "/"); ok {
		plan.dest, _ = gitops.PushDestination(ctx, dir, remote)
	}
	if plan.dest == "" {
		return "", gitops.ErrNoRemote
	}
	a, err := b.approvals.Create(ctx, approvals.CreateRequest{
		SessionID: sessionID,
		Risk:      "HIGH RISK",
		Workspace: dir,
		Action:    pushAction(plan, st),
	})
	if err != nil {
		return "", err
	}
	go b.awaitAndPush(a, plan)
	return a.ID, nil
}

// pushAction is the approval action for plan, shown with the repository
// status st (its preview's first line names the workspace; Recover reads it).
func pushAction(p pushPlan, st gitops.Status) approvals.Action {
	// Branch, upstream and subject are shown escaped (doc 38 §13.19 R12-7):
	// a name with a bidirectional override reads as another remote.
	v := approvals.VisibleText
	st.Branch, st.Upstream, st.LastSubject, p.workspace = v(st.Branch), v(st.Upstream), v(st.LastSubject), v(p.workspace)
	return approvals.Action{
		Tool:        "git_push",
		Params:      p.params(),
		Command:     fmt.Sprintf("git push %s (branch %s, %d commit(s))", st.Upstream, st.Branch, st.Ahead),
		Description: fmt.Sprintf("Push %s to %s", st.Branch, st.Upstream),
		Preview: fmt.Sprintf("Workspace: %s\nBranch: %s -> %s\nDestination: %s\nCommits to push: %d\nLatest: %s %s",
			p.workspace, st.Branch, st.Upstream, v(gitops.ShownDestination(p.dest)), st.Ahead, st.LastHash, st.LastSubject),
	}
}

// pushPlan is exactly what an approved push sends.
type pushPlan struct {
	dir, workspace, branch, upstream, head string
	dest                                   string // the remote's push URL(s), as git resolves them
}

// params are the approval's action parameters (part of its action hash).
func (p pushPlan) params() map[string]any {
	// The destination is bound by its hash: a URL may carry a token, which
	// must not be stored with the approval.
	sum := sha256.Sum256([]byte(p.dest))
	return map[string]any{"workspace": p.workspace, "branch": p.branch, "upstream": p.upstream, "head": p.head,
		"destination_sha256": hex.EncodeToString(sum[:])}
}

// awaitAndPush waits for the person's decision and pushes on approval.
func (b gitPushBackend) awaitAndPush(a approvals.Approval, p pushPlan) {
	wctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt.Add(time.Minute))
	defer cancel()
	done, err := b.approvals.Wait(wctx, a.ID)
	if err != nil || done.Status != approvals.Approved {
		return
	}
	b.push(done, p)
}

// push acts on an approved push exactly once: it claims the approval first
// (single use, replicated in a cluster, and durable across restarts), then
// pushes exactly the approved commit, or refuses if the repository moved.
func (b gitPushBackend) push(a approvals.Approval, p pushPlan) {
	ctx := context.Background()
	detail := map[string]any{"workspace": p.workspace, "approval": a.ID, "upstream": p.upstream, "head": p.head}
	if b.stopped != nil && b.stopped() {
		b.log.Warn("git push not run: the emergency stop is on; it runs after a person releases the stop and Gubern restarts", "approval", a.ID)
		return
	}
	// Decision D19: a push leaves the machine, so it runs only once its audit
	// record is durably written. Refusing before the claim keeps the approval
	// usable: Recover retries it at the next start.
	if b.audit != nil {
		if err := b.audit.Append(ctx, a.DecidedBy, "workspace.git.push.intent", p.workspace, detail); err != nil {
			b.log.Error("git push not run: its audit record could not be written", "approval", a.ID, "err", err)
			return
		}
	}
	if _, err := b.approvals.Consume(ctx, a.ID, "git-push:"+a.ID); err != nil {
		b.log.Warn("git push not run: its approval was already used", "approval", a.ID, "err", err)
		return
	}
	out, perr := gitops.PushApproved(ctx, p.dir, p.branch, p.upstream, p.head, p.dest)
	action := "workspace.git.pushed"
	switch {
	case errors.Is(perr, gitops.ErrChanged):
		// The repository moved after the person approved: the approval
		// doesn't cover what would be pushed now.
		action = "workspace.git.push_refused"
		detail["reason"] = "changed-since-approval"
		b.log.Warn("git push refused: the branch changed after approval", "workspace", p.workspace, "approval", a.ID)
	case perr != nil:
		detail["error"] = perr.Error()
		b.log.Warn("git push failed after approval", "workspace", p.workspace, "error", perr)
	default:
		detail["result"] = strings.TrimSpace(out)
	}
	if b.audit != nil {
		_ = b.audit.Append(ctx, a.DecidedBy, action, p.workspace, detail)
	}
}

// Recover picks up push approvals a previous process left behind (R3 G-6),
// so an approved push isn't lost to a restart and is never run twice:
//   - approved and unused: pushed now, if the repository still matches
//     exactly what was approved (the action hash is rebuilt from the current
//     state and must equal the approved one); otherwise refused and audited;
//   - still pending: its waiter is re-armed, so a later approval pushes.
//
// A push whose repository no longer matches is planned with no commit, so
// PushApproved refuses it rather than sending something else.
func (b gitPushBackend) Recover(ctx context.Context) {
	for _, status := range []approvals.Status{approvals.Approved, approvals.Pending} {
		list, err := b.approvals.List(approvals.Filter{Status: status})
		if err != nil {
			b.log.Warn("git push recovery: listing approvals failed", "err", err)
			return
		}
		for _, a := range list {
			if a.Tool != "git_push" || a.ConsumedBy != "" || a.Workspace == "" {
				continue
			}
			p := b.planFromRecord(ctx, a)
			if status == approvals.Approved {
				b.log.Info("git push recovery: acting on an approved push left by a restart", "approval", a.ID)
				b.push(a, p)
				continue
			}
			go b.awaitAndPush(a, p)
		}
	}
}

// planFromRecord rebuilds the push an approval covers from the repository's
// current state, keeping its commit only when the rebuilt action hashes to
// the approved one (nothing changed since the person saw it).
func (b gitPushBackend) planFromRecord(ctx context.Context, a approvals.Approval) pushPlan {
	workspace := strings.TrimPrefix(strings.SplitN(a.Preview, "\n", 2)[0], "Workspace: ")
	p := pushPlan{dir: a.Workspace, workspace: workspace}
	st, err := gitops.Read(ctx, a.Workspace)
	if err != nil {
		return p
	}
	head, err := gitops.Head(ctx, a.Workspace)
	if err != nil {
		return p
	}
	p.branch, p.upstream = st.Branch, st.Upstream
	if remote, _, ok := strings.Cut(st.Upstream, "/"); ok {
		p.dest, _ = gitops.PushDestination(ctx, a.Workspace, remote)
	}
	candidate := p
	candidate.head = head
	action := approvals.Action{Tool: "git_push", Params: candidate.params(), Command: a.Command, Description: a.Description, Preview: a.Preview}
	if approvals.HashAction(action) == a.ActionHash {
		return candidate
	}
	return p // no commit: PushApproved refuses (changed since approval)
}
