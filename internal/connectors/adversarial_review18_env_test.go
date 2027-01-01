package connectors

// Re-review 18 (independent, fresh context): R17-6 widened envDenied to
// "the Java, Node, Perl, Ruby, shell, CA-bundle and GIT_* variables that
// load code or switch off checks". Connectors are usually started with
// npx or uvx, or are .NET, Python or PowerShell programs; these variables
// load code into them, or switch where their code is downloaded from.

import "testing"

// FINDING candidate (Low): variables that load code into the connector
// process, or change the package source npx/uvx download its code from,
// are still accepted in a connector's plain environment.
func TestRR18_EnvDeniedMissesCodeLoadingVariables(t *testing.T) {
	var allowed []string
	for _, name := range []string{
		// .NET: a startup hook assembly, a profiler DLL loaded into the process.
		"DOTNET_STARTUP_HOOKS", "CORECLR_ENABLE_PROFILING", "CORECLR_PROFILER_PATH", "COR_ENABLE_PROFILING", "COR_PROFILER_PATH",
		// npx / npm: the registry the connector's package comes from, and node options for npm-run scripts.
		"NPM_CONFIG_REGISTRY", "npm_config_registry", "NPM_CONFIG_NODE_OPTIONS",
		// uvx / pip: the index the connector's package comes from.
		"UV_INDEX_URL", "UV_DEFAULT_INDEX", "PIP_INDEX_URL", "PIP_EXTRA_INDEX_URL",
		// Python: a warnings filter imports the module it names; user site dir.
		"PYTHONWARNINGS", "PYTHONUSERBASE",
		// PowerShell module autoload path; Electron apps run as plain Node.
		"PSModulePath", "ELECTRON_RUN_AS_NODE",
		// TLS session keys written to a file the agent can read.
		"SSLKEYLOGFILE",
		// Controls: refused since R17-6.
		"NODE_OPTIONS", "JAVA_TOOL_OPTIONS", "GIT_SSH_COMMAND",
	} {
		if !envDenied(name) {
			allowed = append(allowed, name)
		}
	}
	for _, c := range []string{"NODE_OPTIONS", "JAVA_TOOL_OPTIONS", "GIT_SSH_COMMAND"} {
		for _, a := range allowed {
			if a == c {
				t.Fatalf("control: %s should be refused (R17-6)", c)
			}
		}
	}
	if len(allowed) > 0 {
		t.Errorf("FINDING (Low): a connector's plain environment may still set variables that load code into it or "+
			"switch its package source (the card shows them, but R17-6's backstop misses them): %v", allowed)
	}
}
