package eventlog

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRunTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Fix the failing build in ~/app":                                    "Fix the failing build in ~/app",
		`/agent --check "make test" deploy the fix`:                         "deploy the fix",
		"/agent --workspace=app --network off   set up\nbackups":            "set up",
		"/team ship the README refresh":                                     "ship the README refresh",
		"research what changed in Go 1.26?":                                 "what changed in Go 1.26?",
		"use key sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA now": "use key [REDACTED] now",
	} {
		got := RunTitle(in)
		if strings.Contains(want, "[REDACTED]") {
			if strings.Contains(got, "AAAAAAAA") {
				t.Errorf("RunTitle(%q) = %q: the secret survived", in, got)
			}
			continue
		}
		if got != want {
			t.Errorf("RunTitle(%q) = %q, want %q", in, got, want)
		}
	}
	long := RunTitle(strings.Repeat("word ", 40))
	if n := len([]rune(long)); n > titleMax || !strings.HasSuffix(long, "…") {
		t.Errorf("long title %q (%d chars)", long, n)
	}
}

func TestSetTitle_IsStoredAndListed(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "events.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	run, _, _, err := l.StartRun(t.Context(), "s1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetTitle(run.ID, `/agent --check "go test ./..." Rotate the TLS certificates`); err != nil {
		t.Fatal(err)
	}
	got, err := l.Get(run.ID)
	if err != nil || got.Title != "Rotate the TLS certificates" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	runs, err := l.Runs("s1", 10)
	if err != nil || len(runs) != 1 || runs[0].Title != "Rotate the TLS certificates" {
		t.Errorf("Runs = %+v, %v", runs, err)
	}
}
