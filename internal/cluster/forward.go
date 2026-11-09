package cluster

// Forwarding replicated writes from a follower to the leader over the
// management API (Track P.2). Requests carry an HMAC-SHA256 over a timestamp
// and the body, keyed by the cluster secret, so only cluster members can
// propose writes. The route is only served in cluster mode.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// ApplyPath is the management API route a leader serves forwarded writes on.
const ApplyPath = "/internal/cluster/apply"

const (
	hdrTime     = "X-Gubern-Cluster-Time"
	hdrSig      = "X-Gubern-Cluster-Sig"
	maxSkew     = 60 * time.Second
	maxApplyLen = 1 << 20
)

func sign(secret []byte, ts string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts))
	m.Write([]byte{'\n'})
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// HTTPForwarder returns a ForwardFunc that posts commands to the leader's
// management API. addrOf maps a node id to its API address (host:port).
func HTTPForwarder(secret []byte, addrOf func(nodeID string) string, client *http.Client) ForwardFunc {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return func(ctx context.Context, leaderID string, cmd []byte) ([]byte, error) {
		addr := addrOf(leaderID)
		if addr == "" {
			return nil, fmt.Errorf("no API address known for leader %s", leaderID)
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+ApplyPath, bytes.NewReader(cmd))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrTime, ts)
		req.Header.Set(hdrSig, sign(secret, ts, cmd))
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(io.LimitReader(resp.Body, maxApplyLen))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusConflict {
			return nil, ErrNotLeader
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("leader answered %d: %s", resp.StatusCode, bytes.TrimSpace(out))
		}
		return out, nil
	}
}

// ApplyHandler serves forwarded writes on the leader. It rejects requests
// without a valid signature or with a timestamp more than a minute off.
func ApplyHandler(secret []byte, rep *Replicator) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxApplyLen+1))
		if err != nil || len(body) > maxApplyLen {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		ts := r.Header.Get(hdrTime)
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if d := time.Since(time.Unix(sec, 0)); d > maxSkew || d < -maxSkew {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		want := sign(secret, ts, body)
		if !hmac.Equal([]byte(want), []byte(r.Header.Get(hdrSig))) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		out, err := rep.HandleForwarded(body)
		if errors.Is(err, ErrNotLeader) {
			http.Error(w, "not the leader", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
}
