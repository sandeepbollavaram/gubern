package audit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Audit-key rotation: disposable keys in temp dirs only.

func rotFixture(t *testing.T) (*Log, string, string) {
	t.Helper()
	dir := t.TempDir()
	logPath, keyPath := filepath.Join(dir, "audit.log"), filepath.Join(dir, "audit-keys.json")
	l, err := NewLog(logPath, []byte("original-test-key-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return l, logPath, keyPath
}

func add(t *testing.T, l *Log, action string) {
	t.Helper()
	if err := l.Append(context.Background(), "owner", action, "x", map[string]any{"n": action}); err != nil {
		t.Fatal(err)
	}
}

// reopen opens the log from disk with the original key and the key file.
func reopen(t *testing.T, logPath, keyPath string) *Log {
	t.Helper()
	l, err := NewLog(logPath, []byte("original-test-key-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeys(l, keyPath); err != nil {
		t.Fatal(err)
	}
	return l
}

func lines(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, _ := os.ReadFile(path)
	var out []map[string]any
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		_ = json.Unmarshal([]byte(ln), &m)
		out = append(out, m)
	}
	return out
}

func rewrite(t *testing.T, path string, edit func([]map[string]any)) {
	t.Helper()
	ls := lines(t, path)
	edit(ls)
	var sb strings.Builder
	for _, m := range ls {
		b, _ := json.Marshal(m)
		sb.Write(append(b, '\n'))
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Normal rotation: history keeps its signatures (byte for byte), the
// handover is in the chain, new entries name the new key, and everything
// verifies, also after a restart.
func TestRotation_Normal(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	add(t, l, "before.1")
	add(t, l, "before.2")
	before, _ := os.ReadFile(logPath)
	k1, err := RotateKey(l, keyPath, "owner", "scheduled rotation")
	if err != nil || k1.ID != "k1" || k1.State != "active" {
		t.Fatalf("rotate = %+v %v", k1, err)
	}
	add(t, l, "after.1")
	after, _ := os.ReadFile(logPath)
	if !strings.HasPrefix(string(after), string(before)) {
		t.Fatal("rotation rewrote earlier records")
	}
	ls := lines(t, logPath)
	if ls[2]["action"] != RotationAction || ls[2]["kid"] != nil || ls[3]["kid"] != "k1" || ls[3]["v"].(float64) != 3 {
		t.Fatalf("entries = %v / %v", ls[2], ls[3])
	}
	if err := l.Verify(); err != nil {
		t.Fatal(err)
	}
	l2 := reopen(t, logPath, keyPath)
	if l2.CurrentKID() != "k1" {
		t.Fatalf("after restart signing with %q", l2.CurrentKID())
	}
	add(t, l2, "after.2")
	if err := l2.Verify(); err != nil {
		t.Fatal(err)
	}
	// A second rotation chains on.
	if k2, err := RotateKey(l2, keyPath, "owner", "again"); err != nil || k2.ID != "k2" {
		t.Fatalf("second rotation = %+v %v", k2, err)
	}
	add(t, l2, "after.3")
	if err := reopen(t, logPath, keyPath).Verify(); err != nil {
		t.Fatal(err)
	}
}

// An invalid key is refused; rotating to the current or an unknown key is
// refused; a key can't be re-registered with different bytes.
func TestRotation_InvalidKeys(t *testing.T) {
	l, _, _ := rotFixture(t)
	if err := l.AddKey(KeyInfo{ID: "k9", Key: []byte("short")}); err == nil {
		t.Fatal("a short key was accepted")
	}
	if err := l.rotate("owner", "x", "k9"); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("rotate to an unknown key: %v", err)
	}
	k := KeyInfo{ID: "k1", Key: make([]byte, 32)}
	_ = l.AddKey(k)
	other := KeyInfo{ID: "k1", Key: append(make([]byte, 31), 1)}
	if err := l.AddKey(other); !errors.Is(err, ErrKeySubstituted) {
		t.Fatalf("re-registering k1: %v", err)
	}
	if err := l.rotate("owner", "x", ""); err == nil {
		t.Fatal("rotated to the original key")
	}
	if _, err := RotateKey(l, filepath.Join(t.TempDir(), "k.json"), "owner", " "); err == nil {
		t.Fatal("rotation without a reason")
	}
}

// Crash after the new key was saved, before the handover entry: the
// pending key is dropped; nothing was signed with it.
func TestRotation_CrashBeforeHandover(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	add(t, l, "a")
	_ = saveKeyFile(keyPath, KeyFile{Keys: []KeyInfo{{ID: "k1", Key: make([]byte, 32), State: "pending"}}})
	l2 := reopen(t, logPath, keyPath)
	kf, _ := LoadKeyFile(keyPath)
	if l2.CurrentKID() != "" || len(kf.Keys) != 0 {
		t.Fatalf("after recovery: kid=%q keys=%+v", l2.CurrentKID(), kf.Keys)
	}
	add(t, l2, "b")
	if err := l2.Verify(); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateKey(l2, keyPath, "owner", "retry"); err != nil {
		t.Fatalf("rotation after recovery: %v", err)
	}
}

// Crash after the handover entry, before the key file was updated: the
// next start completes the rotation; a new rotation is refused meanwhile.
func TestRotation_CrashAfterHandover(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	add(t, l, "a")
	pending := KeyInfo{ID: "k1", Key: []byte("0123456789abcdef0123456789abcdef"), State: "pending"}
	_ = saveKeyFile(keyPath, KeyFile{Keys: []KeyInfo{pending}})
	_ = l.AddKey(pending)
	if err := l.rotate("owner", "x", "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateKey(l, keyPath, "owner", "duplicate"); !errors.Is(err, ErrBadRotation) {
		t.Fatalf("rotation while one is pending: %v", err)
	}
	l2 := reopen(t, logPath, keyPath)
	kf, _ := LoadKeyFile(keyPath)
	if l2.CurrentKID() != "k1" || kf.Current != "k1" || kf.Keys[0].State != "active" {
		t.Fatalf("not completed: kid=%q kf=%+v", l2.CurrentKID(), kf)
	}
	add(t, l2, "b")
	if err := l2.Verify(); err != nil {
		t.Fatal(err)
	}
}

// A missing historical key: verification says so, and signing refuses
// rather than writing under a guessed key.
func TestRotation_MissingKey(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	add(t, l, "a")
	if _, err := RotateKey(l, keyPath, "owner", "x"); err != nil {
		t.Fatal(err)
	}
	add(t, l, "b")
	_ = os.Remove(keyPath)
	l2, _ := NewLog(logPath, []byte("original-test-key-0123456789abcdef"))
	if err := l2.Verify(); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("verify without k1: %v", err)
	}
	if err := l2.Append(context.Background(), "o", "c", "x", nil); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("append without the current key: %v", err)
	}
}

// Wrong key identifier, substituted key, modified rotation event, modified
// historical entry: each is detected.
func TestRotation_Tampering(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		l, logPath, keyPath := rotFixture(t)
		add(t, l, "a")
		add(t, l, "b")
		if _, err := RotateKey(l, keyPath, "owner", "x"); err != nil {
			t.Fatal(err)
		}
		add(t, l, "c")
		return logPath, keyPath
	}
	cases := map[string]func(t *testing.T, logPath, keyPath string){
		"wrong kid": func(t *testing.T, logPath, _ string) {
			rewrite(t, logPath, func(ls []map[string]any) { delete(ls[3], "kid") })
		},
		"modified rotation": func(t *testing.T, logPath, _ string) {
			rewrite(t, logPath, func(ls []map[string]any) { ls[2]["detail"].(map[string]any)["next_fp"] = strings.Repeat("0", 64) })
		},
		"modified history": func(t *testing.T, logPath, _ string) {
			rewrite(t, logPath, func(ls []map[string]any) { ls[0]["actor"] = "mallory" })
		},
		"substituted key": func(t *testing.T, _, keyPath string) {
			kf, _ := LoadKeyFile(keyPath)
			kf.Keys[0].Key = []byte("ffffffffffffffffffffffffffffffff")
			_ = saveKeyFile(keyPath, kf)
		},
		"key changed without rotation": func(t *testing.T, logPath, _ string) {
			rewrite(t, logPath, func(ls []map[string]any) { ls[2]["action"] = "x.renamed" })
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			logPath, keyPath := setup(t)
			tamper(t, logPath, keyPath)
			l, err := NewLog(logPath, []byte("original-test-key-0123456789abcdef"))
			if err != nil {
				t.Fatal(err)
			}
			kf, _ := LoadKeyFile(keyPath)
			for _, k := range kf.Keys {
				_ = l.AddKey(k)
			}
			if err := l.Verify(); err == nil {
				t.Fatal("tampering not detected")
			}
		})
	}
}

// A compromised key is revoked: entries it signs afterwards fail
// verification; earlier ones still verify. The current key can't be
// revoked without rotating away first.
func TestRotation_Revocation(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	if _, err := RotateKey(l, keyPath, "owner", "x"); err != nil {
		t.Fatal(err)
	}
	add(t, l, "signed-by-k1")
	if err := RevokeKey(l, keyPath, "k1", time.Now()); !errors.Is(err, ErrBadRotation) {
		t.Fatalf("revoking the current key: %v", err)
	}
	if _, err := RotateKey(l, keyPath, "owner", "k1 compromised"); err != nil {
		t.Fatal(err)
	}
	if err := RevokeKey(l, keyPath, "k1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := reopen(t, logPath, keyPath).Verify(); err != nil {
		t.Fatalf("history signed before the revocation must still verify: %v", err)
	}
	// An attacker with k1 forges a later entry signed by it.
	kf, _ := LoadKeyFile(keyPath)
	forger := &Log{path: logPath, key: []byte("original-test-key-0123456789abcdef"), keys: map[string]KeyInfo{"k1": kf.Keys[0]}}
	ls := lines(t, logPath)
	last := ls[len(ls)-1]
	e := Entry{Seq: uint64(last["seq"].(float64)) + 1, Timestamp: time.Now().Add(time.Second).UTC(), Actor: "mallory", Action: "forged", Resource: "x", V: 3, KID: "k1"}
	e.Hash, _ = forger.entryHash(last["hash"].(string), e)
	b, _ := json.Marshal(e)
	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
	if err := reopen(t, logPath, keyPath).Verify(); err == nil {
		t.Fatal("an entry signed by a revoked key after revocation verified")
	}
}

// After an archival the new live log continues with the current key.
func TestRotation_AfterArchival(t *testing.T) {
	l, logPath, keyPath := rotFixture(t)
	add(t, l, "a")
	if _, err := RotateKey(l, keyPath, "owner", "x"); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(logPath, 0); err != nil { // what archiveLocked does after compressing
		t.Fatal(err)
	}
	l2 := reopen(t, logPath, keyPath)
	if l2.CurrentKID() != "k1" {
		t.Fatalf("empty live log signs with %q, want k1", l2.CurrentKID())
	}
	add(t, l2, "b")
	if err := l2.Verify(); err != nil {
		t.Fatal(err)
	}
}
