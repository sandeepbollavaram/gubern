package models

import (
	"testing"
	"time"
)

// G-MOD-4: numbers are measured (with a date) or unknown; recommendations
// are always estimates with their rule.
func TestHardware_MeasuredOrUnknownAndEstimates(t *testing.T) {
	now := time.Now()
	h := MeasureHardware(now)
	for name, f := range map[string]Fact{"os": h.OS, "arch": h.Arch, "cpus": h.CPUs} {
		if f.Evidence != Measured || !f.At.Equal(now) {
			t.Errorf("%s: %+v", name, f)
		}
	}
	if h.MemTotal.Evidence == Measured && h.MemTotal.Value.(uint64) == 0 {
		t.Error("measured memory of 0")
	}
	if h.GPU.Evidence != Unknown {
		t.Error("a GPU must be unknown, not claimed absent")
	}
	if len(h.Fits) == 0 || h.FitsRule == "" {
		t.Fatal("no recommendations or rule")
	}
	for _, f := range h.Fits {
		if f.Evidence != Estimate {
			t.Fatalf("a recommendation not labelled estimate: %+v", f)
		}
	}
	t.Logf("memory %v (%s); cpus %v", h.MemTotal.Value, h.MemTotal.Source, h.CPUs.Value)
}
