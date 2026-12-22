package agents

import (
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Language servers and the project's own code (E12; E3 review info finding).
//
// lsp_diagnostics and lsp_navigate run with no approval, so by default they
// may only start a server that won't run the project's code. That is gopls,
// held to it by its environment. The others can: rust-analyzer runs build
// scripts and obeys .cargo/config, the TypeScript server loads the project's
// own plugins, and Python's server loads lint hooks from the project's
// files, which an agent may just have written. They start only when the
// owner names them in agents.lsp.project_code, in the protected config.

// restrictedLanguages never run project code under lspEnv.
var restrictedLanguages = map[string]bool{"go": true}

// ErrLSPProjectCode is the refusal for a server that can run project code.
var ErrLSPProjectCode = errors.New("agents: this language server can run the project's code, so it isn't started")

var lspTrust struct {
	mu      sync.RWMutex
	allowed []string
}

// AllowLSPProjectCode sets the languages whose servers may start although
// they can run project code (agents.lsp.project_code). Set once at start.
func AllowLSPProjectCode(languages []string) {
	lspTrust.mu.Lock()
	defer lspTrust.mu.Unlock()
	lspTrust.allowed = slices.Clone(languages)
}

// lspMayStart reports whether the server for lang may start.
func lspMayStart(lang string) bool {
	if restrictedLanguages[lang] {
		return true
	}
	lspTrust.mu.RLock()
	defer lspTrust.mu.RUnlock()
	return slices.Contains(lspTrust.allowed, lang)
}

func lspRefusal(lang string) string {
	return fmt.Sprintf("not started: the %s language server can run the project's code (build scripts or plugins), and this check runs without asking. "+
		"To allow it on this server, add %q to agents.lsp.project_code in the config.", lang, lang)
}

// lspEnv is a language server's environment: what building needs, and none of
// the server's secrets. For Go it also forbids downloading modules or
// toolchains, editing go.mod, and running a C compiler.
func lspEnv(lang string) []string {
	env := BuildEnv()
	if lang == "go" {
		// Later entries win.
		env = append(env, "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly -buildvcs=false", "CGO_ENABLED=0")
	}
	return env
}
