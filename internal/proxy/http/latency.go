package proxyhttp

import (
	"sort"
	"time"
)

// Traffic over the recent window, measured from real proxied requests: how
// many there were, how many failed (transport errors and 5xx), and the
// median and 95th-percentile time to the backend's response headers.
// Nothing is estimated; with no requests in the window the times are zero
// and Requests says so.

const (
	// latencyWindow is how far back the summary looks.
	latencyWindow = 5 * time.Minute
	// latencySamples bounds memory per backend: the most recent requests in
	// the window, so a busy backend is summarised over its last few hundred.
	latencySamples = 512
)

// Traffic summarises recent requests.
type Traffic struct {
	Requests int           `json:"requests"`
	Errors   int           `json:"errors"`
	P50      time.Duration `json:"-"`
	P95      time.Duration `json:"-"`
	// Window is the period the summary covers.
	Window time.Duration `json:"-"`
}

type sample struct {
	at  time.Time
	dur time.Duration
	ok  bool
}

// samples is a ring of the latest requests to one backend.
type samples struct {
	buf  [latencySamples]sample
	next int
	n    int
}

func (s *samples) add(x sample) {
	s.buf[s.next] = x
	s.next = (s.next + 1) % latencySamples
	if s.n < latencySamples {
		s.n++
	}
}

// recent appends the samples newer than since to out.
func (s *samples) recent(since time.Time, out []sample) []sample {
	for i := 0; i < s.n; i++ {
		x := s.buf[i]
		if x.at.After(since) {
			out = append(out, x)
		}
	}
	return out
}

// summarise turns samples into a Traffic summary.
func summarise(xs []sample, window time.Duration) Traffic {
	t := Traffic{Requests: len(xs), Window: window}
	if len(xs) == 0 {
		return t
	}
	d := make([]time.Duration, 0, len(xs))
	for _, x := range xs {
		if !x.ok {
			t.Errors++
		}
		// Failed connections carry no meaningful response time.
		if x.ok || x.dur > 0 {
			d = append(d, x.dur)
		}
	}
	if len(d) == 0 {
		return t
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	t.P50 = percentile(d, .50)
	t.P95 = percentile(d, .95)
	return t
}

// percentile is the nearest-rank percentile of sorted values.
func percentile(sorted []time.Duration, p float64) time.Duration {
	i := int(p*float64(len(sorted))+.999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}
