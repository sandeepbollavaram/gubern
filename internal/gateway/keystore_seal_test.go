package gateway

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20"
)

// storedByEarlierVersion is a key in the form used before keys were sealed.
func storedByEarlierVersion(t *testing.T, encKey []byte, key string) string {
	t.Helper()
	nonce := make([]byte, chacha20.NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	c, err := chacha20.NewUnauthenticatedCipher(encKey, nonce)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(key))
	c.XORKeyStream(out, []byte(key))
	return base64.StdEncoding.EncodeToString(append(nonce, out...))
}

func sealStore(t *testing.T) (path string, encKey []byte, s *KeyStore) {
	t.Helper()
	path, encKey = filepath.Join(t.TempDir(), "keyslots.db"), make([]byte, 32)
	if _, err := rand.Read(encKey); err != nil {
		t.Fatal(err)
	}
	s, err := NewKeyStore(path, encKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return path, encKey, s
}

func stored(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var v string
	if err := db.QueryRow(`SELECT api_key_enc FROM key_slots WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A key that was changed, moved to another slot, or whose slot was pointed at
// another provider or address must not open.
func TestKeyStore_ChangedKeyIsRefused(t *testing.T) {
	_, _, s := sealStore(t)
	add := func() {
		for _, id := range []string{"a", "b"} {
			if err := s.Add(KeySlot{ID: id, Provider: "openai", Endpoint: "https://api.example.com", APIKey: "sk-of-" + id}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add()
	if got, err := s.GetDecrypted("a"); err != nil || got.APIKey != "sk-of-a" {
		t.Fatalf("untouched key: %+v, %v", got, err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored(t, s.db, "a"), sealedPrefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	for name, change := range map[string]struct {
		sql  string
		args []any
	}{
		"one bit":          {`UPDATE key_slots SET api_key_enc=? WHERE id='a'`, []any{sealedPrefix + base64.StdEncoding.EncodeToString(raw)}},
		"another slot's":   {`UPDATE key_slots SET api_key_enc=(SELECT api_key_enc FROM key_slots WHERE id='b') WHERE id='a'`, nil},
		"another address":  {`UPDATE key_slots SET endpoint='https://elsewhere.example' WHERE id='a'`, nil},
		"another provider": {`UPDATE key_slots SET provider='groq' WHERE id='a'`, nil},
		"cut short":        {`UPDATE key_slots SET api_key_enc='v2:AAAA' WHERE id='a'`, nil},
		"no seal":          {`UPDATE key_slots SET api_key_enc=? WHERE id='a'`, []any{storedByEarlierVersion(t, s.encKey, "sk-planted")}},
	} {
		if _, err := s.db.Exec(change.sql, change.args...); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetDecrypted("a"); err == nil {
			t.Errorf("%s: opened as %q", name, got.APIKey)
		} else if strings.Contains(err.Error(), "sk-") {
			t.Errorf("%s: the error shows a key: %v", name, err)
		}
		add()
	}
}

// Keys from an earlier version are sealed on the first open and still work.
func TestKeyStore_SealsEarlierKeysOnce(t *testing.T) {
	path, encKey, s := sealStore(t)
	for _, id := range []string{"a", "b", "none"} {
		slot := KeySlot{ID: id, Provider: "openai", APIKey: "x"}
		if id == "none" {
			slot.APIKey = ""
		}
		if err := s.Add(slot); err != nil {
			t.Fatal(err)
		}
	}
	old := map[string]string{}
	for _, id := range []string{"a", "b"} {
		old[id] = storedByEarlierVersion(t, encKey, "sk-old-"+id)
		if _, err := s.db.Exec(`UPDATE key_slots SET api_key_enc=? WHERE id=?`, old[id], id); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path + ".sealed"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := NewKeyStore(path, encKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for id, want := range map[string]string{"a": "sk-old-a", "b": "sk-old-b", "none": ""} {
		got, err := s.GetDecrypted(id)
		if err != nil || got.APIKey != want {
			t.Errorf("%s: %+v, %v", id, got, err)
		}
		if v := stored(t, s.db, id); want != "" && !strings.HasPrefix(v, sealedPrefix) {
			t.Errorf("%s is still stored unsealed", id)
		}
	}
	for _, f := range []string{path, path + "-wal"} {
		if b, err := os.ReadFile(f); err == nil && old["a"] != "" && strings.Contains(string(b), old["a"]) {
			t.Errorf("the old form is still in %s", filepath.Base(f))
		}
	}
	// An unsealed key that appears later isn't taken as an earlier one.
	if _, err := s.db.Exec(`UPDATE key_slots SET api_key_enc=? WHERE id='a'`, storedByEarlierVersion(t, encKey, "sk-planted")); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = NewKeyStore(path, encKey); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if got, err := s.GetDecrypted("a"); err == nil {
		t.Errorf("a planted key was accepted: %q", got.APIKey)
	}
}

// One start with the wrong master key must not turn the stored keys into
// sealed noise: they work again when the right key is back.
func TestKeyStore_WrongMasterKeyLosesNothing(t *testing.T) {
	path, encKey, s := sealStore(t)
	if err := s.Add(KeySlot{ID: "a", Provider: "openai", APIKey: "x"}); err != nil {
		t.Fatal(err)
	}
	old := storedByEarlierVersion(t, encKey, "sk-old-and-long-enough-to-tell")
	if _, err := s.db.Exec(`UPDATE key_slots SET api_key_enc=? WHERE id='a'`, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + ".sealed"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	wrong, err := NewKeyStore(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := wrong.GetDecrypted("a"); err == nil {
		t.Errorf("opened as %q with the wrong master key", got.APIKey)
	}
	if v := stored(t, wrong.db, "a"); v != old {
		t.Error("the stored key was rewritten")
	}
	_ = wrong.Close()
	back, err := NewKeyStore(path, encKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Close() }()
	if got, err := back.GetDecrypted("a"); err != nil || got.APIKey != "sk-old-and-long-enough-to-tell" {
		t.Errorf("with the right key back: %+v, %v", got, err)
	}
}
