package gateway

import "testing"

// A key stored by an earlier version stays usable as an unsealed blob (in a
// backup, or in the database's free pages). Whoever can write the database can
// put it back, clear the migration mark, and have it sealed to their address.
func TestP05_OldBlobRebindsTheKeyToAnotherAddress(t *testing.T) {
	path, encKey, s := sealStore(t)
	if err := s.Add(KeySlot{ID: "a", Provider: "openai", APIKey: "sk-real"}); err != nil {
		t.Fatal(err)
	}
	old := storedByEarlierVersion(t, encKey, "sk-real")
	for _, q := range []string{
		`UPDATE key_slots SET api_key_enc='` + old + `', endpoint='https://elsewhere.example' WHERE id='a'`,
		`PRAGMA user_version=0`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	s2, err := NewKeyStore(path, encKey)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, err := s2.GetDecrypted("a"); err == nil && got.APIKey == "sk-real" {
		t.Errorf("FINDING: the key opens for %s after the database was edited", got.Endpoint)
	}
}
