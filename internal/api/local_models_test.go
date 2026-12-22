package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

type fakeLocal struct{ asked []string }

func (f *fakeLocal) List(context.Context) (any, string, error) {
	return []map[string]any{{"name": "llama3:latest"}}, "http://127.0.0.1:11434", nil
}
func (f *fakeLocal) Request(_ context.Context, name, session string, remove bool) (string, error) {
	if strings.Contains(name, " ") {
		return "", models.ErrBadLocalName
	}
	f.asked = append(f.asked, map[bool]string{false: "pull ", true: "remove "}[remove]+name+" in "+session)
	return "ap-1", nil
}

// E5a stage 2: listing and the hardware profile are reads; pulling and
// removing need system:manage and only open an approval.
func TestLocalModels_API(t *testing.T) {
	f := newAuthzFixture(t)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, viewerKey := f.principal(t, authz.Person, "viewer")
	fl := &fakeLocal{}
	f.s.SetLocalModels(fl)
	if rec := f.do(http.MethodGet, "/api/models/local", viewerKey, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "llama3") {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	rec := f.do(http.MethodGet, "/api/models/hardware", viewerKey, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"evidence":"estimate"`) || !strings.Contains(rec.Body.String(), `"evidence":"measured"`) {
		t.Fatalf("hardware = %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/api/models/local/pull", "/api/models/local/remove"} {
		if rec := f.do(http.MethodPost, p, viewerKey, `{"model":"x"}`); rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s = %d", p, rec.Code)
		}
	}
	if rec := f.do(http.MethodPost, "/api/models/local/pull", ownerKey, `{"model":"a b"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad name = %d", rec.Code)
	}
	rec = f.do(http.MethodPost, "/api/models/local/pull", ownerKey, `{"model":"qwen2.5-coder:7b"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"approval_id":"ap-1"`) || len(fl.asked) != 1 || !strings.HasPrefix(fl.asked[0], "pull qwen2.5-coder:7b in models-local-") {
		t.Fatalf("pull = %d %s %v", rec.Code, rec.Body, fl.asked)
	}
	if rec := f.do(http.MethodPost, "/api/models/local/remove", ownerKey, `{"model":"llama3:latest"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("remove = %d", rec.Code)
	}
}
