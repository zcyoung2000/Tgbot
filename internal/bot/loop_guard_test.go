package bot

import (
	"testing"

	"tgbot/internal/config"
	"tgbot/internal/provider"
)

func TestLoopGuardSteersAt5AndStopsUnattendedAt20(t *testing.T) {
	steered := 0
	stopped := 0
	g := newLoopGuard(
		(config.LoopGuardConfig{}).Effective(config.LoopGuardConfig{}),
		true,
		func(string) { steered++ },
		func(string) { stopped++ },
	)
	for i := 1; i <= 20; i++ {
		g.observe(provider.Event{Kind: "tool", Tool: "bash", Input: "make test"})
		g.observe(provider.Event{Kind: "tool_output", Tool: "bash", Text: "exit status 1"})
		g.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: true})
		if i == 5 && steered != 1 {
			t.Fatalf("expected steer at failure 5, got %d", steered)
		}
		if i < 20 && stopped != 0 {
			t.Fatalf("stopped too early at failure %d", i)
		}
	}
	if stopped != 1 || !g.wasStopped() {
		t.Fatalf("expected stop at failure 20, stopped=%d wasStopped=%v", stopped, g.wasStopped())
	}

	// Success resets streak.
	g2 := newLoopGuard((config.LoopGuardConfig{}).Effective(config.LoopGuardConfig{}), false, func(string) {
		t.Fatal("should not steer after reset")
	}, nil)
	for i := 0; i < 4; i++ {
		g2.observe(provider.Event{Kind: "tool", Tool: "bash", Input: "cmd"})
		g2.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: true})
	}
	g2.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: false})
	g2.observe(provider.Event{Kind: "tool", Tool: "bash", Input: "cmd"})
	g2.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: true})
}
