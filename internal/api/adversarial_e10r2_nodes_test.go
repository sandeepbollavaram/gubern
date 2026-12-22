package api

import (
	"net/http"
	"strings"
	"testing"
)

// E10 scoped re-review: the relay-header refusal on the node routes.

func r2Header(t *testing.T, r *nodeRig, key, path, body, header, value string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if header != "" {
		req.Header[header] = []string{value} // exactly as written, no canonicalisation
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// Every header the shared list names, on every node route, from the loopback
// connection of the test server, is refused; the control without a header
// is not.
func TestE10R2_RelayHeadersAreRefusedOnEveryNodeRoute(t *testing.T) {
	r := newNodeRig(t)
	st := e10Enrol(t, r, "lab")
	if c := r2Header(t, r, st.Key, "/api/node/poll", `{"version":1}`, "", ""); c != http.StatusOK {
		t.Fatalf("control poll = %d", c)
	}
	for _, h := range relayHeaders {
		for _, route := range []struct{ path, body, key string }{
			{"/api/node/poll", `{"version":1}`, st.Key},
			{"/api/node/result", `{"version":1,"grant_id":"x","result":{"status":"done"}}`, st.Key},
			{"/api/nodes/enroll", `{"version":1,"code":"nope"}`, ""},
		} {
			if c := r2Header(t, r, route.key, route.path, route.body, h, "203.0.113.9"); c != http.StatusForbidden {
				t.Errorf("FINDING: %s with %s answered %d, not 403", route.path, h, c)
			}
		}
	}
}

// Other headers proxies and CDNs add. Not in the shared list: a request
// carrying only these is treated as direct. Recorded as a finding of low
// weight (the known limit is "a forwarder that adds no header"; these add one).
func TestE10R2_OtherProxyHeadersAreNotRecognised(t *testing.T) {
	r := newNodeRig(t)
	st := e10Enrol(t, r, "lab")
	var missed []string
	for _, h := range []string{"Via", "X-Forwarded-Port", "X-Original-Forwarded-For", "X-Cluster-Client-Ip", "Fastly-Client-Ip", "X-Azure-Clientip", "X-Originating-Ip", "Client-Ip"} {
		if c := r2Header(t, r, st.Key, "/api/node/poll", `{"version":1}`, h, "203.0.113.9"); c != http.StatusForbidden {
			missed = append(missed, h)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING: (info) a proxy that adds only one of these headers is treated as a direct private peer: %v", missed)
	}
}
