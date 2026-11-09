package auth

// Replicating the API key store (Track P.2c): a key issued on one node works
// on every node, and a revoked key is refused everywhere. Only bcrypt hashes
// travel through the cluster; plaintext secrets never leave the node that
// issued them.
//
// Keys created before the cluster is attached (the local operator's key at
// startup) are kept locally and queued; FlushPending replicates them once a
// leader exists. Until then they still work on this node.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// KeyStoreName is the API key store's name in the replicated log.
const KeyStoreName = "apikeys"

// ErrClusterNotReady is returned by key changes that can't wait (revoking)
// before the cluster is attached.
var ErrClusterNotReady = errors.New("auth: the cluster isn't ready yet; try again in a moment")

// KeyProposer replicates a write (the cluster Replicator).
type KeyProposer interface {
	Propose(ctx context.Context, store, op string, args any) ([]byte, error)
	NodeID() string
}

// KeyErrorCodes maps Apply's error codes to sentinels for the cluster.
func KeyErrorCodes() map[string]error {
	return map[string]error{"apikey_revoked": ErrRevoked}
}

type keyCodedErr struct {
	code string
	err  error
}

func (e *keyCodedErr) Error() string { return e.err.Error() }
func (e *keyCodedErr) Code() string  { return e.code }
func (e *keyCodedErr) Unwrap() error { return e.err }

type revokeArgs struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// Clustered marks the store as part of a cluster (before it is attached).
func (s *APIKeyStore) Clustered() {
	s.mu.Lock()
	s.clustered = true
	s.mu.Unlock()
}

// Replicate attaches the cluster: from now on key changes are replicated.
func (s *APIKeyStore) Replicate(p KeyProposer) {
	s.mu.Lock()
	s.rep = p
	s.mu.Unlock()
}

func (s *APIKeyStore) replication() (KeyProposer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rep, s.clustered
}

// put stores key: replicated when attached; locally and queued when the
// store is clustered but not attached yet; locally otherwise.
func (s *APIKeyStore) put(key APIKey) error {
	p, clustered := s.replication()
	if p != nil {
		_, err := p.Propose(context.Background(), KeyStoreName, "put", key)
		return err
	}
	s.mu.Lock()
	if _, gone := s.revoked[key.ID]; gone {
		s.mu.Unlock()
		return ErrRevoked
	}
	s.keys[key.ID] = key
	if clustered {
		s.pending = append(s.pending, key)
	}
	path := s.path
	s.mu.Unlock()
	if path != "" {
		return s.Save(path)
	}
	return nil
}

// FlushPending replicates the keys created before the cluster was attached.
// It needs a leader; call it until it succeeds.
func (s *APIKeyStore) FlushPending(ctx context.Context) error {
	p, _ := s.replication()
	if p == nil {
		return ErrClusterNotReady
	}
	s.mu.RLock()
	pending := append([]APIKey(nil), s.pending...)
	s.mu.RUnlock()
	for _, k := range pending {
		if _, err := p.Propose(ctx, KeyStoreName, "put", k); err != nil && !errors.Is(err, ErrRevoked) {
			return err
		}
		s.mu.Lock()
		for i, q := range s.pending {
			if q.ID == k.ID {
				s.pending = append(s.pending[:i], s.pending[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}
	return nil
}

// Seed replicates this node's whole key store as the cluster's starting
// point (the node that bootstraps a fresh cluster from an existing install).
func (s *APIKeyStore) Seed(ctx context.Context, p KeyProposer) error {
	var b bytes.Buffer
	if err := s.Snapshot(&b); err != nil {
		return err
	}
	_, err := p.Propose(ctx, KeyStoreName, "seed", b.String())
	return err
}

// Apply performs one replicated key change. Keys arrive already hashed, so
// it is deterministic.
func (s *APIKeyStore) Apply(op string, args []byte, at time.Time, _ string) ([]byte, error) {
	switch op {
	case "put":
		var k APIKey
		if err := json.Unmarshal(args, &k); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if _, gone := s.revoked[k.ID]; gone {
			s.mu.Unlock()
			return nil, &keyCodedErr{"apikey_revoked", ErrRevoked}
		}
		s.keys[k.ID] = k
		path := s.path
		s.mu.Unlock()
		return nil, s.saveIfSet(path)
	case "revoke":
		var r revokeArgs
		if err := json.Unmarshal(args, &r); err != nil {
			return nil, err
		}
		s.mu.Lock()
		delete(s.keys, r.ID)
		if r.ID != "" {
			if _, ok := s.revoked[r.ID]; !ok {
				s.revoked[r.ID] = r.At
			}
		}
		path := s.path
		s.mu.Unlock()
		return nil, s.saveIfSet(path)
	case "seed":
		var dump string
		if err := json.Unmarshal(args, &dump); err != nil {
			return nil, err
		}
		return nil, s.Restore(bytes.NewReader([]byte(dump)))
	}
	return nil, fmt.Errorf("auth: unknown key store op %q", op)
}

func (s *APIKeyStore) saveIfSet(path string) error {
	if path == "" {
		return nil
	}
	return s.Save(path)
}

// Snapshot writes every key (hashes) and tombstone, as the file format.
func (s *APIKeyStore) Snapshot(w io.Writer) error {
	s.mu.RLock()
	keys := make([]APIKey, 0, len(s.keys)+len(s.revoked))
	for _, k := range s.keys {
		keys = append(keys, k)
	}
	for id, at := range s.revoked {
		keys = append(keys, APIKey{ID: id, RevokedAt: at})
	}
	s.mu.RUnlock()
	return json.NewEncoder(w).Encode(keys)
}

// Restore replaces the replicated keys with the snapshot. Keys still queued
// for the cluster stay usable here until FlushPending replicates them.
func (s *APIKeyStore) Restore(r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var keys []APIKey
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &keys); err != nil {
			return fmt.Errorf("auth: restoring key store: %w", err)
		}
	}
	m := make(map[string]APIKey, len(keys))
	rv := make(map[string]time.Time)
	for _, k := range keys {
		if !k.RevokedAt.IsZero() {
			rv[k.ID] = k.RevokedAt
			continue
		}
		m[k.ID] = k
	}
	s.mu.Lock()
	for _, k := range s.pending {
		if _, gone := rv[k.ID]; !gone {
			m[k.ID] = k
		}
	}
	for id := range rv {
		delete(m, id)
	}
	s.keys, s.revoked = m, rv
	path := s.path
	s.mu.Unlock()
	return s.saveIfSet(path)
}
