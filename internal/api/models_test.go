package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

type fakeModels struct {
	set    models.Settings
	probes int
	evals  int
}

func (f *fakeModels) Registry() []models.Entry {
	return []models.Entry{{ID: "ollama/qwen", Provider: "ollama", Model: "qwen",
		Local: models.Fact{Value: true, Evidence: models.Declared}, Tools: models.UnknownFact()}}
}
func (f *fakeModels) Evaluate(_ context.Context, id string) (models.Evaluation, error) {
	switch id {
	case "ollama/qwen":
		f.evals++
		return models.Evaluation{Passed: 5, Total: 5, ToolCallsOK: true}, nil
	case "openai/x":
		return models.Evaluation{}, models.ErrNotLocal
	}
	return models.Evaluation{}, models.ErrUnknownModel
}
func (f *fakeModels) Settings() models.Settings { return f.set }
func (f *fakeModels) Probe(context.Context) (int, error) {
	f.probes++
	return 1, nil
}
func (f *fakeModels) SetRoles(by string, roles map[string][]string) (models.Settings, error) {
	f.set.Roles, f.set.By = roles, by
	return f.set, nil
}
func (f *fakeModels) SetOffline(by string, on bool) (models.Settings, error) {
	f.set.Offline, f.set.By = on, by
	return f.set, nil
}

// E5a stage 1: the registry is readable with the read scope; changing the
// policy needs system:manage, is validated and audited; turning strict
// offline off widens egress and is refused from a paired device.
func TestModels_API(t *testing.T) {
	f := newAuthzFixture(t)
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(auditPath, []byte("test-key"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetAuditLog(al)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, viewerKey := f.principal(t, authz.Person, "viewer")

	// No gateway: listing is an empty registry that says so (M-8); a probe
	// still says nothing is configured.
	if rec := f.do(http.MethodGet, "/api/models", ownerKey, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("no gateway list = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/api/models/probe", ownerKey, "{}"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no gateway probe = %d", rec.Code)
	}
	fm := &fakeModels{}
	f.s.SetModels(fm)
	rec := f.do(http.MethodGet, "/api/models", viewerKey, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"evidence":"declared"`) || !strings.Contains(rec.Body.String(), `"roles":["default","code","research","summarize"]`) {
		t.Fatalf("viewer read = %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/models/roles", `{"roles":{"default":["ollama/qwen"]}}`},
		{http.MethodPut, "/api/models/offline", `{"offline":true}`},
		{http.MethodPost, "/api/models/probe", ""},
	} {
		if rec := f.do(c.method, c.path, viewerKey, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s = %d, want 403", c.method, c.path, rec.Code)
		}
	}
	if rec := f.do(http.MethodPut, "/api/models/roles", ownerKey, `{"roles":{"admin":["ollama/qwen"]}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown role = %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/models/roles", ownerKey, `{"roles":{"code":["qwen"]}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a model without a provider = %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/models/roles", ownerKey, `{"roles":{"code":["ollama/qwen"]}}`); rec.Code != http.StatusOK || fm.set.Roles["code"][0] != "ollama/qwen" {
		t.Fatalf("set roles = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodPut, "/api/models/offline", ownerKey, `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no value = %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/models/offline", ownerKey, `{"offline":true}`); rec.Code != http.StatusOK || !fm.set.Offline {
		t.Fatalf("offline on = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/models/probe", ownerKey, ""); rec.Code != http.StatusOK || fm.probes != 1 || !strings.Contains(rec.Body.String(), `"probed":1`) {
		t.Fatalf("probe = %d %s", rec.Code, rec.Body)
	}

	// A paired device can't turn strict offline off.
	code, p := f.pair(t, ownerKey, `{"purpose":"device","label":"phone","scopes":["agents:read","system:manage"]}`)
	if code != http.StatusCreated {
		t.Fatalf("pairing a device = %d", code)
	}
	st, dev := f.redeem(t, p.Code)
	if st != http.StatusCreated {
		t.Fatalf("redeem = %d", st)
	}
	rec = f.do(http.MethodPut, "/api/models/offline", dev.Secret, `{"offline":false}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a device turned strict offline off: %d", rec.Code)
	}
	t.Logf("device refused: %s", strings.TrimSpace(rec.Body.String()))
	if !fm.set.Offline {
		t.Fatal("strict offline went off")
	}
	if rec := f.do(http.MethodPut, "/api/models/offline", ownerKey, `{"offline":false}`); rec.Code != http.StatusOK || fm.set.Offline {
		t.Fatalf("the owner at the PC turns it off = %d", rec.Code)
	}
	for _, route := range []string{"PUT /api/models/roles", "PUT /api/models/offline", "POST /api/models/probe"} {
		if routeScopes[route] != authz.SystemManage {
			t.Errorf("%s needs %s", route, routeScopes[route])
		}
	}
	// The audit records the intent before each change.
	raw, _ := os.ReadFile(auditPath)
	for _, want := range []string{"models.roles.intent", "models.offline.intent", "models.offline_on", "models.offline_off"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in the audit log", want)
		}
	}
}

// E5b V3: evaluating needs system:manage, is audited before and after, and
// refuses what it can't or mustn't evaluate.
func TestModels_Evaluate(t *testing.T) {
	f := newAuthzFixture(t)
	fm := &fakeModels{}
	f.s.SetModels(fm)
	_, owner := f.principal(t, authz.Person, "owner")
	_, viewer := f.principal(t, authz.Person, "viewer")
	body := `{"model":"ollama/qwen"}`
	if rec := f.do(http.MethodPost, "/api/models/evaluate", viewer, body); rec.Code != http.StatusForbidden || fm.evals != 0 {
		t.Fatalf("viewer = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/models/evaluate", owner, body); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"passed":5`) {
		t.Fatalf("owner = %d %s", rec.Code, rec.Body)
	}
	for b, want := range map[string]int{
		`{}`: http.StatusBadRequest, `{"model":"openai/x"}`: http.StatusConflict, `{"model":"ollama/none"}`: http.StatusNotFound,
	} {
		if rec := f.do(http.MethodPost, "/api/models/evaluate", owner, b); rec.Code != want {
			t.Errorf("%s = %d, want %d (%s)", b, rec.Code, want, rec.Body)
		}
	}
	brokenAudit(t, f.s)
	if rec := f.do(http.MethodPost, "/api/models/evaluate", owner, body); rec.Code != http.StatusServiceUnavailable || fm.evals != 1 {
		t.Errorf("with the audit down = %d, %d evaluations", rec.Code, fm.evals)
	}
}
