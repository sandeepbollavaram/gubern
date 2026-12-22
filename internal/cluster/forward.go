package cluster

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ApplyPath is served on just one listener for the selected transport.
const ApplyPath = "/internal/cluster/apply"

const (
	hdrNonce    = "X-Gubern-Cluster-Nonce"
	maxNonces   = 65536
	hdrTime     = "X-Gubern-Cluster-Time"
	hdrSig      = "X-Gubern-Cluster-Sig"
	maxSkew     = 60 * time.Second
	maxApplyLen = 1 << 20
)

func sign(secret []byte, prefix string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(prefix))
	m.Write([]byte{'\n'})
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// Separate the two transports and bind the nonce into the signature.
func forwardMAC(secret []byte, scheme, ts, nonce string, body []byte) string {
	return sign(secret, "gubern forward v1\n"+scheme+"\n"+ts+"\n"+nonce, body)
}

// HTTPForwarder is the management API transport for HTTP clusters.
func HTTPForwarder(secret []byte, addrOf func(string) string, client *http.Client) ForwardFunc {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return func(ctx context.Context, leaderID string, cmd []byte) ([]byte, error) {
		return sendForward(ctx, client, "http", addrOf(leaderID), secret, cmd, time.Now())
	}
}

func sendForward(ctx context.Context, client *http.Client, scheme, addr string, secret, cmd []byte, now time.Time) ([]byte, error) {
	if addr == "" {
		return nil, errPeer
	}
	if len(cmd) > maxApplyLen {
		return nil, errors.New("cluster: forwarded write too large")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, scheme+"://"+addr+ApplyPath, bytes.NewReader(cmd))
	if err != nil {
		return nil, errors.New("cluster: invalid forwarding address")
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	var raw [16]byte
	rand.Read(raw[:])
	nonce := hex.EncodeToString(raw[:])
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(hdrTime, ts)
	req.Header.Set(hdrNonce, nonce)
	req.Header.Set(hdrSig, forwardMAC(secret, scheme, ts, nonce, cmd))
	// Never deliver credentials or the write to a redirect target.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("cluster: forwarding request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusConflict {
		return nil, ErrNotLeader
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cluster: leader answered %d", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxApplyLen+1))
	if err != nil || len(out) > maxApplyLen {
		return nil, errors.New("cluster: invalid forwarding response")
	}
	return out, nil
}

// Nonces survive the entire acceptance window, including future-dated
// requests. Refuse new writes at capacity instead of evicting live entries.
type nonceCache struct {
	mu    sync.Mutex
	until map[string]int64
	swept int64
}

func (c *nonceCache) accept(nonce string, sec, now int64) bool {
	const skew = int64(maxSkew / time.Second)
	if sec < now-skew || sec > now+skew {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until == nil {
		c.until = make(map[string]int64)
	}
	if c.swept != now {
		for n, expiry := range c.until {
			if expiry < now {
				delete(c.until, n)
			}
		}
		c.swept = now
	}
	if _, ok := c.until[nonce]; ok || len(c.until) >= maxNonces {
		return false
	}
	// A header substring can otherwise retain the entire incoming line.
	c.until[strings.Clone(nonce)] = sec + skew
	return true
}

// ApplyHandler authenticates HTTP forwards. A Manager shares one handler
// for its lifetime so re-registering a route never resets the nonce cache.
func ApplyHandler(secret []byte, rep *Replicator) http.Handler {
	return applyHandler(secret, rep, nil)
}

func applyHandler(secret []byte, rep *Replicator, identity *forwardingTLS) http.Handler {
	var seen nonceCache
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ApplyPath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxApplyLen+1))
		if err != nil || len(body) > maxApplyLen {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		scheme, now := "http", time.Now
		if identity != nil {
			scheme, now = "https", identity.now
		}
		ts, nonce := r.Header.Get(hdrTime), r.Header.Get(hdrNonce)
		sec, err := strconv.ParseInt(ts, 10, 64)
		if len(secret) == 0 || err != nil || ts != strconv.FormatInt(sec, 10) || len(nonce) != 32 ||
			len(r.Header.Values(hdrNonce)) != 1 || len(r.Header.Values(hdrTime)) != 1 || len(r.Header.Values(hdrSig)) != 1 ||
			!hmac.Equal([]byte(forwardMAC(secret, scheme, ts, nonce, body)), []byte(r.Header.Get(hdrSig))) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if identity != nil {
			if r.TLS == nil {
				http.NotFound(w, r)
				return
			}
			// Recheck membership at use, even if the handshake preceded a departure.
			id, err := identity.peer(*r.TLS, "")
			var origin struct{ Node string }
			if err != nil || json.Unmarshal(body, &origin) != nil || origin.Node != id {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		if !seen.accept(nonce, sec, now().Unix()) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		out, err := rep.HandleForwarded(body)
		if errors.Is(err, ErrNotLeader) {
			http.Error(w, "not the leader", http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "apply failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
}
