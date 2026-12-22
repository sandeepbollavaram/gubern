package nodes

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

// Ledger is the node's record of the grants it has started. A grant is
// written and synced to disk before its command starts, so a crash, a
// restart or a repeated message can never run it twice.
type Ledger struct {
	mu   sync.Mutex
	f    *os.File
	lock *os.File // held while open: one node per ledger
	used map[string]bool
}

// OpenLedger opens (or creates) the ledger at path.
func OpenLedger(path string) (*Ledger, error) {
	// Locked before it is read: two processes would each keep their own
	// memory of what has run.
	lock, err := lockFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("nodes: opening the ledger: %w", err)
	}
	l := &Ledger{f: f, lock: lock, used: map[string]bool{}}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if id := strings.TrimSpace(sc.Text()); id != "" {
			l.used[id] = true
		}
	}
	if err := sc.Err(); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("nodes: reading the ledger: %w", err)
	}
	// A line cut short by a crash must not join the next one.
	if _, err := f.WriteString("\n"); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("nodes: writing the ledger: %w", err)
	}
	return l, nil
}

// Claim records id as started. It returns ErrReplay when it already is, and
// an error (so nothing runs) when the record can't be made durable.
func (l *Ledger) Claim(id string) error {
	if id == "" || strings.ContainsAny(id, "\r\n \t") {
		return errors.New("nodes: bad grant id")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.used[id] {
		return ErrReplay
	}
	if _, err := l.f.WriteString(id + "\n"); err != nil {
		return fmt.Errorf("nodes: writing the ledger: %w", err)
	}
	if err := l.f.Sync(); err != nil {
		return fmt.Errorf("nodes: syncing the ledger: %w", err)
	}
	l.used[id] = true
	return nil
}

// Close closes the ledger.
func (l *Ledger) Close() error {
	err := l.f.Close()
	if cerr := l.lock.Close(); err == nil {
		err = cerr
	}
	return err
}
