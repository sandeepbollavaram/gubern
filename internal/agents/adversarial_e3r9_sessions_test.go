package agents

// Ninth E3 core security review (2026-11-28): session identity in the JSON
// conversation memory (the fallback when the SQLite store can't open). A
// test that shows a real problem FAILS with a message starting "FINDING:".

import (
	"testing"
)

// The API's session ids are case-sensitive (resource_owners compares
// exactly; reservedSession's "slack-" prefix too), but the JSON memory
// names its file <session>.json, and NTFS/APFS fold case. A principal that
// claims "SLACK-T1-U1" (valid, not reserved) reads the Slack person's
// "slack-T1-U1" history, and the same for any known session id in another
// case. The SQLite store (the default) keys exactly and is not affected.
func TestE3R9_Memory_JSONFallbackFoldsSessionCase(t *testing.T) {
	dir := t.TempDir()
	m := NewMemory(dir)
	m.SessionID = "slack-T1-U1"
	m.Append("user", "my bank PIN is in notes.txt")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	other := NewMemory(dir)
	if err := other.Load("SLACK-T1-U1"); err != nil {
		t.Logf("case-sensitive file system: %v", err)
		return
	}
	if len(other.Recent(0)) > 0 {
		t.Errorf("FINDING (Low): the JSON conversation memory returned session slack-T1-U1's history for the different, "+
			"claimable session id SLACK-T1-U1 (%d message(s)); file names fold case, session ownership doesn't", len(other.Recent(0)))
	}
}
