package messaging

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUsageLedger_TodayIsTheCalendarDayAndSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	day := time.Date(2026, 11, 12, 23, 30, 0, 0, time.Local)

	l := newUsageLedger()
	if err := l.load(path); err != nil {
		t.Fatal(err)
	}
	l.add(day, "claude-sonnet-5-5", 1000, 0.5)
	l.add(day, "claude-sonnet-5-5", 500, 0.25)
	l.add(day, "llama3.2", 200, 0)
	l.flush()

	// A restart: a new ledger reads the same file.
	l2 := newUsageLedger()
	if err := l2.load(path); err != nil {
		t.Fatal(err)
	}
	if usd, n := l2.today(day); usd != 0.75 || n != 3 {
		t.Fatalf("after restart today = $%v / %d requests, want $0.75 / 3", usd, n)
	}
	// Thirty-one minutes later it is a new day: the budget starts again.
	if usd, n := l2.today(day.Add(31 * time.Minute)); usd != 0 || n != 0 {
		t.Errorf("next day = $%v / %d, want nothing", usd, n)
	}

	h := l2.history(day.Add(31*time.Minute), 3)
	if len(h) != 3 || h[1].Date != "2026-11-12" || h[2].Date != "2026-11-13" || h[0].USD != 0 {
		t.Fatalf("history = %+v", h)
	}
	if h[1].Requests != 3 || h[1].Tokens != 1700 || len(h[1].Models) != 2 || h[1].Models[0].Model != "claude-sonnet-5-5" || h[1].Models[0].Requests != 2 {
		t.Errorf("day = %+v", h[1])
	}
}

func TestUsageLedger_UsageBeforeTheLoadIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	day := time.Date(2026, 11, 12, 10, 0, 0, 0, time.Local)
	a := newUsageLedger()
	_ = a.load(path)
	a.add(day, "m", 10, 1)
	a.flush()

	b := newUsageLedger()
	b.add(day, "m", 10, 2) // recorded during startup, before the ledger loaded
	if err := b.load(path); err != nil {
		t.Fatal(err)
	}
	if usd, n := b.today(day); usd != 3 || n != 2 {
		t.Errorf("today = $%v / %d, want $3 / 2", usd, n)
	}
}

func TestUsageLedger_ADamagedFileIsKeptAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := newUsageLedger()
	if err := l.load(path); err == nil {
		t.Fatal("a damaged ledger loaded without error")
	}
	if _, err := os.Stat(path + ".damaged"); err != nil {
		t.Errorf("damaged ledger not kept: %v", err)
	}
}

func TestUsageLedger_KeepsNinetyDays(t *testing.T) {
	l := newUsageLedger()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	for i := 0; i < 120; i++ {
		l.add(start.AddDate(0, 0, i), "m", 1, 1)
	}
	if len(l.days) > ledgerDays+1 {
		t.Errorf("kept %d days, want at most %d", len(l.days), ledgerDays+1)
	}
}

func TestAIGateway_BudgetHoldsAcrossARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	cfg := AIGatewayConfig{
		Providers:    []AIProvider{{Name: ProviderOpenAI, APIKey: "k", Models: []string{"gpt-4o-mini"}}},
		CostPerToken: map[string]float64{"gpt-4o-mini": 0.001},
		DailyBudget:  1,
	}
	g, err := NewAIGateway(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = g.SetUsageLedger(path)
	g.recordCost("gpt-4o-mini", 1000) // $1: the budget is used up
	g.FlushUsage()
	if !g.budgetExceeded() {
		t.Fatal("budget not exceeded at $1 of $1")
	}

	// Before the ledger, a restart reset the day's spend to zero.
	g2, _ := NewAIGateway(cfg)
	if err := g2.SetUsageLedger(path); err != nil {
		t.Fatal(err)
	}
	if !g2.budgetExceeded() {
		t.Error("a restart lifted the daily budget")
	}
}
