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
	"net"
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
	hdrRun      = "X-Gubern-Cluster-Run"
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

// forwardMAC separates the two transports and binds the member the write is
// for, so a captured one can't be played to another leader, and the nonce.
func forwardMAC(secret []byte, scheme, to, ts, nonce string, body []byte) string {
	return sign(secret, "gubern forward v1\n"+scheme+"\n"+to+"\n"+ts+"\n"+nonce, body)
}

// HTTPForwarder is the management API transport for HTTP clusters.
func HTTPForwarder(secret []byte, addrOf func(string) string, client *http.Client) ForwardFunc {
	if client == nil {
		// No proxy: it would carry a readable write off the cluster's network.
		client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
			DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			IdleConnTimeout: 90 * time.Second,
		}}
	}
	var runs sync.Map // leader ID -> the run it last said it is in
	return func(ctx context.Context, leaderID string, cmd []byte) ([]byte, error) {
		run, _ := runs.Load(leaderID)
		known, _ := run.(string)
		out, err := sendForwardRun(ctx, client, "http", addrOf(leaderID), leaderID, known, secret, cmd, time.Now())
		var other otherRunError
		if errors.As(err, &other) {
			// The first write to this leader, or it restarted: nothing was
			// applied. Sign again for the run it is in now.
			runs.Store(leaderID, other.run)
			out, err = sendForwardRun(ctx, client, "http", addrOf(leaderID), leaderID, other.run, secret, cmd, time.Now())
		}
		return out, err
	}
}

// otherRunError: the write was signed for another run of the leader's process.
// The nonces a leader has seen are kept in memory, so over plain HTTP a
// captured write could be played to it again right after a restart; a write is
// therefore good for one run. Over mutual TLS nothing can be captured.
type otherRunError struct{ run string }

func (otherRunError) Error() string { return "cluster: the leader has restarted" }

// forRun is the member a write is for, in one run of its process.
func forRun(member, run string) string {
	if run == "" {
		return member
	}
	return member + "\n" + run
}

func sendForward(ctx context.Context, client *http.Client, scheme, addr, to string, secret, cmd []byte, now time.Time) ([]byte, error) {
	return sendForwardRun(ctx, client, scheme, addr, to, "", secret, cmd, now)
}

func sendForwardRun(ctx context.Context, client *http.Client, scheme, addr, to, run string, secret, cmd []byte, now time.Time) ([]byte, error) {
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
	req.Header.Set(hdrSig, forwardMAC(secret, scheme, forRun(to, run), ts, nonce, cmd))
	if run != "" {
		req.Header.Set(hdrRun, run)
	}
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
	if next := resp.Header.Get(hdrRun); resp.StatusCode == http.StatusPreconditionRequired && len(next) == 32 {
		return nil, otherRunError{next}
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
	run := ""
	if identity == nil {
		var raw [16]byte
		rand.Read(raw[:])
		run = hex.EncodeToString(raw[:])
	}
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
			!hmac.Equal([]byte(forwardMAC(secret, scheme, forRun(rep.NodeID(), r.Header.Get(hdrRun)), ts, nonce, body)), []byte(r.Header.Get(hdrSig))) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get(hdrRun) != run {
			w.Header().Set(hdrRun, run)
			http.Error(w, "signed for another run", http.StatusPreconditionRequired)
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
