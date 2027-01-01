package models

import (
	"fmt"
	"runtime"
	"time"
)

// Hardware is this machine's profile for choosing local models (E5a stage 2,
// G-MOD-4): measured numbers, each with its evidence and date, and
// recommendations that are always labelled estimates with their rule.
type Hardware struct {
	OS       Fact `json:"os"`
	Arch     Fact `json:"arch"`
	CPUs     Fact `json:"cpus"`
	MemTotal Fact `json:"memory_total_bytes"`
	MemFree  Fact `json:"memory_free_bytes"`
	// GPU is unknown: nothing here detects one, and absence isn't claimed.
	GPU Fact `json:"gpu"`
	// Fits lists model sizes that should fit, as an estimate.
	Fits     []Fit  `json:"fits"`
	FitsRule string `json:"fits_rule"`
}

// Fit is one estimated model size.
type Fit struct {
	Params   string   `json:"params"` // e.g. "7B"
	NeedsGB  float64  `json:"needs_gb"`
	Fits     bool     `json:"fits"`
	Evidence Evidence `json:"evidence"` // always "estimate"
}

// Estimate labels a recommendation computed from a rule, not observed.
const Estimate Evidence = "estimate"

// fitsRule is shown with every recommendation.
const fitsRule = "a 4-bit quantised model needs about 0.6 GB per billion parameters plus 1.5 GB; it fits when that is at most 70% of total memory"

// MeasureHardware reads this machine's profile.
func MeasureHardware(now time.Time) Hardware {
	m := func(v any, src string) Fact { return Fact{Value: v, Evidence: Measured, At: now, Source: src} }
	h := Hardware{
		OS:       m(runtime.GOOS, "the Go runtime"),
		Arch:     m(runtime.GOARCH, "the Go runtime"),
		CPUs:     m(runtime.NumCPU(), "the Go runtime (logical CPUs)"),
		GPU:      Fact{Evidence: Unknown, Source: "no GPU detection on this server"},
		MemTotal: UnknownFact(), MemFree: UnknownFact(),
		FitsRule: fitsRule,
	}
	total, free, src, err := memory()
	if err == nil && total > 0 {
		h.MemTotal = m(total, src)
		h.MemFree = m(free, src)
	} else if err != nil {
		h.MemTotal.Source = "couldn't read: " + err.Error()
	}
	for _, b := range []float64{1, 3, 7, 8, 13, 14, 32, 70} {
		need := 0.6*b + 1.5
		f := Fit{Params: fmt.Sprintf("%gB", b), NeedsGB: need, Evidence: Estimate}
		if total > 0 {
			f.Fits = need*float64(1<<30) <= 0.7*float64(total)
		}
		h.Fits = append(h.Fits, f)
	}
	return h
}
