package api

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// The OpenAPI document (docs/openapi.yaml) is generated from the route
// table the server enforces: every route in routeScopes and publicRoutes,
// exactly once, with its scope, whether it is loopback-trusted and whether
// it needs a person. A route added, removed or re-scoped without
// regenerating the document fails TestOpenAPI_MatchesRoutes, so the
// document can't drift from the code (E3 "docs matching the code").
//
// Regenerate with:
//
//	GUBERN_UPDATE_OPENAPI=1 go test -run TestOpenAPI_MatchesRoutes ./internal/api/
//
// Summaries and descriptions already in the file are kept. Request and
// response bodies are not described: see docs/api.md.

const openAPIPath = "../../docs/openapi.yaml"

type openAPIOp struct {
	method, path, pattern string
	scope                 authz.Scope // "" for a public route
	public                string      // the reason a public route needs no credential
	loopback, prefix      bool
}

var (
	patternWildcard = regexp.MustCompile(`\{([A-Za-z0-9_]+)\.\.\.\}`)
	patternParam    = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)
)

// openAPIOps lists every operation, sorted by path then method.
func openAPIOps() []openAPIOp {
	var ops []openAPIOp
	add := func(pattern string, scope authz.Scope, public string) {
		method, path, ok := strings.Cut(pattern, " ")
		methods := []string{strings.ToLower(method)}
		prefix := false
		if !ok { // a methodless prefix pattern ("/webhook/")
			path, methods, prefix = pattern, []string{"get", "post"}, true
		}
		path = strings.TrimSuffix(path, "{$}")
		path = patternWildcard.ReplaceAllString(path, "{$1}")
		if strings.HasSuffix(path, "/") && len(path) > 1 && !prefix {
			prefix = true // "GET /dashboard/" serves everything under it
		}
		for _, m := range methods {
			ops = append(ops, openAPIOp{method: m, path: path, pattern: pattern, scope: scope, public: public,
				loopback: loopbackRoutes[pattern], prefix: prefix})
		}
	}
	for p, sc := range routeScopes {
		add(p, sc, "")
	}
	for p, why := range publicRoutes {
		add(p, "", why)
	}
	order := map[string]int{"get": 0, "put": 1, "post": 2, "patch": 3, "delete": 4}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].path != ops[j].path {
			return ops[i].path < ops[j].path
		}
		return order[ops[i].method] < order[ops[j].method]
	})
	return ops
}

// existingText reads the summary and description each operation already
// has in the document, so regenerating keeps hand-written text.
func existingText(t *testing.T) map[string][2]string {
	t.Helper()
	b, err := os.ReadFile(openAPIPath)
	if err != nil {
		return nil
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Summary     string `yaml:"summary"`
			Description string `yaml:"description"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil
	}
	out := map[string][2]string{}
	for p, methods := range doc.Paths {
		for m, op := range methods {
			out[m+" "+p] = [2]string{op.Summary, op.Description}
		}
	}
	return out
}

func oaQuote(s string) string { return strconv.Quote(s) }

func buildOpenAPI(text map[string][2]string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# Generated from the server's route table (internal/api/authorize.go: routeScopes,")
	w("# publicRoutes, loopbackRoutes) by TestOpenAPI_MatchesRoutes. Don't edit routes by hand:")
	w("#   GUBERN_UPDATE_OPENAPI=1 go test -run TestOpenAPI_MatchesRoutes ./internal/api/")
	w("# Summaries and descriptions are kept when the file is regenerated.")
	w("openapi: 3.0.3")
	w("info:")
	w("  title: Gubern Management API")
	w("  description: |")
	w("    HTTP/JSON control and data plane for a self-hosted Gubern node. Default listen")
	w("    address :9090. Every operation lists the authorization scope the server enforces")
	w("    (x-gubern-scope; deny by default, ownership checked on the server) and whether a")
	w("    trusted loopback caller may use it without a credential (x-gubern-loopback).")
	w("    Request and response bodies are described in docs/api.md, not here.")
	w(`  version: "0.3.0"`)
	w("  license:")
	w("    name: Apache-2.0")
	w("    url: https://www.apache.org/licenses/LICENSE-2.0.html")
	w("servers:")
	w("  - url: http://localhost:9090")
	w("    description: Local management listener")
	w("components:")
	w("  securitySchemes:")
	w("    bearer:")
	w("      type: http")
	w("      scheme: bearer")
	w("      description: %s", oaQuote("An API key (Authorization: Bearer <key>)."))
	w("    session:")
	w("      type: apiKey")
	w("      in: cookie")
	w("      name: %s", sessionCookie)
	w("      description: %s", oaQuote("The dashboard's session (with the "+sessionGuardHeader+" header)."))
	w("paths:")
	cur := ""
	for _, op := range openAPIOps() {
		if op.path != cur {
			cur = op.path
			w("  %s:", oaQuote(op.path))
		}
		w("    %s:", op.method)
		key := op.method + " " + op.path
		summary, desc := "", ""
		if tx, ok := text[key]; ok {
			summary, desc = tx[0], tx[1]
		}
		if summary == "" {
			summary = strings.ToUpper(op.method) + " " + op.path
		}
		w("      summary: %s", oaQuote(summary))
		if desc != "" {
			w("      description: %s", oaQuote(desc))
		}
		w("      operationId: %s", oaQuote(operationID(op)))
		if op.public != "" {
			w("      security: []")
			w("      x-gubern-public: %s", oaQuote(op.public))
		} else {
			w("      security:")
			w("        - bearer: []")
			w("        - session: []")
			w("      x-gubern-scope: %s", oaQuote(string(op.scope)))
			if authz.PersonOnly(op.scope) {
				w("      x-gubern-person-only: true")
			}
		}
		if op.loopback {
			w("      x-gubern-loopback: true")
		}
		if op.prefix {
			w("      x-gubern-prefix: true")
		}
		if params := patternParam.FindAllStringSubmatch(op.path, -1); len(params) > 0 {
			w("      parameters:")
			for _, p := range params {
				w("        - name: %s", p[1])
				w("          in: path")
				w("          required: true")
				w("          schema: {type: string}")
			}
		}
		w("      responses:")
		w(`        default:`)
		w("          description: %s", oaQuote("See docs/api.md. Refusals are 401 (no credential), 403 (scope or ownership) or 503 (audit unavailable)."))
	}
	return b.String()
}

func operationID(op openAPIOp) string {
	s := strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_", ".", "_").Replace(strings.Trim(op.path, "/"))
	if s == "" {
		s = "root"
	}
	return op.method + "_" + s
}

// A1-A3: the document lists every route the server registers, once, with
// the scope the server enforces; it is regenerated, never hand-edited.
func TestOpenAPI_MatchesRoutes(t *testing.T) {
	want := buildOpenAPI(existingText(t))
	if os.Getenv("GUBERN_UPDATE_OPENAPI") == "1" {
		if err := os.WriteFile(openAPIPath, []byte(want), 0o644); err != nil { //nolint:gosec // a tracked doc
			t.Fatal(err)
		}
		t.Logf("wrote %s", filepath.Clean(openAPIPath))
		return
	}
	got, err := os.ReadFile(openAPIPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(got), "\r\n", "\n") != want {
		t.Fatal("docs/openapi.yaml doesn't match the route table (a route was added, removed or re-scoped). Regenerate it:\n" +
			"  GUBERN_UPDATE_OPENAPI=1 go test -run TestOpenAPI_MatchesRoutes ./internal/api/")
	}
}

// A4: the document is valid YAML with one operation per route.
func TestOpenAPI_IsValidAndComplete(t *testing.T) {
	b, err := os.ReadFile(openAPIPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OpenAPI string                               `yaml:"openapi"`
		Paths   map[string]map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("not valid YAML: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("openapi = %q", doc.OpenAPI)
	}
	n, scoped := 0, 0
	ids := map[any]bool{}
	for _, methods := range doc.Paths {
		for _, op := range methods {
			n++
			if ids[op["operationId"]] {
				t.Errorf("duplicate operationId %v", op["operationId"])
			}
			ids[op["operationId"]] = true
			if _, ok := op["x-gubern-scope"]; ok {
				scoped++
			} else if _, ok := op["x-gubern-public"]; !ok {
				t.Errorf("an operation with neither a scope nor a public reason: %v", op["operationId"])
			}
		}
	}
	if want := len(openAPIOps()); n != want {
		t.Fatalf("%d operations in the document, %d routes", n, want)
	}
	if scoped < len(routeScopes) {
		t.Fatalf("%d scoped operations, %d protected routes", scoped, len(routeScopes))
	}
}
