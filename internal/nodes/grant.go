// Package nodes runs a shell command on another machine, an execution node
// (E10 stage 1). It is off unless the owner turns it on (nodes.enabled).
//
// The control plane decides; the node never does. A person approves each
// node_run call; the control plane then signs a grant for exactly that
// command on exactly that node. The node checks the grant, records it so it
// can't run twice, and runs the command only inside an isolated sandbox whose
// one writable folder is the node's workspace. The node dials out, so it
// needs no open port, and it stops its commands when it is told to, when it
// is revoked, or when it can no longer reach the control plane.
package nodes

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ProtocolVersion is the version every grant and message carries; a mismatch
// is refused.
const ProtocolVersion = 1

// MaxGrantLife is the longest a grant may be valid for.
const MaxGrantLife = 2 * time.Minute

// clockSkew is how far a node's clock may be from the control plane's.
const clockSkew = 30 * time.Second

const signingContext = "gubern-node-grant-v1\n"

// Call is the effect a grant authorizes.
type Call struct {
	Command        string `json:"command"`
	Cwd            string `json:"cwd,omitempty"` // relative to the node's workspace
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// Hash identifies exactly this call.
func (c Call) Hash() string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Grant lets one node run one call once.
type Grant struct {
	Version   int    `json:"version"`
	Cluster   string `json:"cluster"`
	ID        string `json:"id"` // also the effect key: it runs once
	Node      string `json:"node"`
	CallHash  string `json:"call_hash"`
	Call      Call   `json:"call"`
	IssuedAt  int64  `json:"issued_at"`  // unix milliseconds
	ExpiresAt int64  `json:"expires_at"` // unix milliseconds
}

// SignedGrant carries the exact bytes that were signed.
type SignedGrant struct {
	Payload []byte `json:"payload"`
	Sig     []byte `json:"sig"`
}

// Why a node refuses a grant.
var (
	ErrSignature = errors.New("nodes: the grant's signature is not the control plane's")
	ErrVersion   = errors.New("nodes: unsupported protocol version")
	ErrCluster   = errors.New("nodes: the grant is for another cluster")
	ErrNode      = errors.New("nodes: the grant is for another node")
	ErrHash      = errors.New("nodes: the grant's call doesn't match its hash")
	ErrExpired   = errors.New("nodes: the grant has expired or is not yet valid")
	ErrReplay    = errors.New("nodes: this grant was already used")
	ErrFolder    = errors.New("nodes: the working folder is outside the node's workspace")
	ErrDenied    = errors.New("nodes: refused by this node's deny list")
	ErrLimits    = errors.New("nodes: the grant's command or time limit is out of bounds")
)

// Sign signs g with the control plane's key.
func Sign(key ed25519.PrivateKey, g Grant) (SignedGrant, error) {
	payload, err := json.Marshal(g)
	if err != nil {
		return SignedGrant{}, fmt.Errorf("nodes: encoding grant: %w", err)
	}
	return SignedGrant{Payload: payload, Sig: ed25519.Sign(key, append([]byte(signingContext), payload...))}, nil
}

// Verify checks, in this order, the signature, the version, the cluster, the
// node, the call hash and the lifetime. Replay, the folder and the deny list
// are the node's next checks.
func Verify(pub ed25519.PublicKey, sg SignedGrant, cluster, node string, now time.Time) (Grant, error) {
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, append([]byte(signingContext), sg.Payload...), sg.Sig) {
		return Grant{}, ErrSignature
	}
	var g Grant
	if err := json.Unmarshal(sg.Payload, &g); err != nil {
		return Grant{}, ErrSignature
	}
	switch {
	case g.Version != ProtocolVersion:
		return g, ErrVersion
	case cluster == "" || g.Cluster != cluster:
		return g, ErrCluster
	case node == "" || g.Node != node:
		return g, ErrNode
	case g.ID == "" || g.CallHash != g.Call.Hash():
		return g, ErrHash
	case g.Call.Command == "" || len(g.Call.Command) > maxCommand || g.Call.TimeoutSeconds < 1 || g.Call.TimeoutSeconds > maxTimeout:
		return g, ErrLimits
	}
	issued, expires := time.UnixMilli(g.IssuedAt), time.UnixMilli(g.ExpiresAt)
	if !now.Before(expires) || now.Add(clockSkew).Before(issued) || expires.Sub(issued) > MaxGrantLife {
		return g, ErrExpired
	}
	return g, nil
}
