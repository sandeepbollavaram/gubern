package agentevents

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestLiveWriter_StreamsBatchedAndBounded(t *testing.T) {
	var mu sync.Mutex
	var got []Event
	ctx := WithSink(context.Background(), func(e Event) {
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	})
	if LiveWriter(ctx) != nil {
		t.Fatal("a writer without a step")
	}
	if LiveWriter(WithStep(context.Background(), "s", "x")) != nil {
		t.Fatal("a writer without a sink")
	}
	w := LiveWriter(WithStep(ctx, "s1", "step-1"))
	_, _ = w.Write([]byte("hello "))
	for range 200 {
		_, _ = w.Write([]byte(strings.Repeat("é", 500))) // 1000 bytes, two-byte runes
	}
	_ = w.Close()
	var all strings.Builder
	for _, e := range got {
		if e.Type != ToolOutput || e.StepID != "step-1" || e.SessionID != "s1" {
			t.Fatalf("event %+v", e)
		}
		if !strings.HasPrefix(e.Text, "é") && !strings.HasPrefix(e.Text, "hello") {
			t.Fatalf("a chunk starts mid-character: %q", e.Text[:4])
		}
		all.WriteString(e.Text)
	}
	if all.Len() > LiveMax || all.Len() < LiveMax-4 {
		t.Fatalf("streamed %d bytes, want about %d (capped)", all.Len(), LiveMax)
	}
	if len(got) > LiveMax/LiveChunk+4 {
		t.Fatalf("%d events; batching failed", len(got))
	}
	if !strings.HasPrefix(all.String(), "hello ") {
		t.Fatal("first bytes lost")
	}
}
