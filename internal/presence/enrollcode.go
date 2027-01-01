package presence

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Enrollment codes are the local procedure that bootstraps, adds and
// recovers authenticators. `gubern presence enroll-code` writes one into the
// protected data directory and prints it once; the person types it on the
// confirmation page. Only its hash is stored. A stolen API key alone can't
// make one: it takes a program running as this user on this computer.
//
//   - a normal code enrolls the first authenticator, or (together with a
//     confirmation by an enrolled one) an additional one;
//   - a recovery code (--recover) enrolls a replacement without an enrolled
//     one (lost or broken device) and revokes every earlier credential.

// CodeTTL is how long a code is valid.
const CodeTTL = 10 * time.Minute

// maxCodeFailures wrong codes burn the code.
const maxCodeFailures = 5

type enrollCode struct {
	Hash     string    `json:"hash"`
	Recover  bool      `json:"recover"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Failures int       `json:"failures"`
}

var codeMu sync.Mutex

func codeHash(code string) string {
	norm := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte("gubern.presence.enroll\x00" + norm))
	return hex.EncodeToString(sum[:])
}

// IssueEnrollCode writes a new code to path (replacing any earlier one) and
// returns it. It is shown once and never stored.
func IssueEnrollCode(path string, recovery bool, now time.Time) (string, error) {
	b := make([]byte, 10) // 80 bits
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	raw := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b) // 16 chars
	code := raw[0:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:16]
	ec := enrollCode{Hash: codeHash(code), Recover: recovery, Created: now.UTC(), Expires: now.Add(CodeTTL).UTC()}
	codeMu.Lock()
	defer codeMu.Unlock()
	if err := writeCode(path, ec); err != nil {
		return "", err
	}
	return code, nil
}

func writeCode(path string, ec enrollCode) error {
	b, _ := json.Marshal(ec)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".presence-code-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func readCode(path string) (enrollCode, error) {
	var ec enrollCode
	b, err := os.ReadFile(path)
	if err != nil {
		return ec, ErrCode
	}
	if json.Unmarshal(b, &ec) != nil || ec.Hash == "" {
		return ec, ErrCode
	}
	return ec, nil
}

// checkCode verifies code against the file without using it up. A wrong
// code counts a failure; too many remove the code.
func checkCode(path, code string, now time.Time) (enrollCode, error) {
	codeMu.Lock()
	defer codeMu.Unlock()
	ec, err := readCode(path)
	if err != nil {
		return ec, err
	}
	if now.After(ec.Expires) {
		_ = os.Remove(path)
		return ec, ErrCode
	}
	if subtle.ConstantTimeCompare([]byte(ec.Hash), []byte(codeHash(code))) != 1 {
		ec.Failures++
		if ec.Failures >= maxCodeFailures {
			_ = os.Remove(path)
		} else {
			_ = writeCode(path, ec)
		}
		return ec, ErrCode
	}
	return ec, nil
}

// consumeCode uses up the code with hash, if it is still the current one.
func consumeCode(path, hash string, now time.Time) error {
	codeMu.Lock()
	defer codeMu.Unlock()
	ec, err := readCode(path)
	if err != nil {
		return err
	}
	if now.After(ec.Expires) {
		_ = os.Remove(path)
		return ErrCode
	}
	if subtle.ConstantTimeCompare([]byte(ec.Hash), []byte(hash)) != 1 {
		return ErrCode
	}
	if err := os.Remove(path); err != nil {
		return ErrCode
	}
	return nil
}
