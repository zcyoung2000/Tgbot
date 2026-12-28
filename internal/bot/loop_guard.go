package bot

import (
	"fmt"
	"strings"
	"sync"

	"tgbot/internal/config"
	"tgbot/internal/provider"
)

type loopGuard struct {
	mu           sync.Mutex
	cfg          config.LoopGuardConfig
	unattended   bool
	lastInput    map[string]string
	lastOutput   map[string]string
	lastSig      string
	streak       int
	steeredCount int
	stopped      bool
	onSteer      func(note string)
	onStop       func(reason string)
}

func newLoopGuard(cfg config.LoopGuardConfig, unattended bool, onSteer, onStop func(string)) *loopGuard {
	return &loopGuard{
		cfg:        cfg,
		unattended: unattended,
		lastInput:  make(map[string]string),
		lastOutput: make(map[string]string),
		onSteer:    onSteer,
		onStop:     onStop,
	}
}

func (g *loopGuard) observe(ev provider.Event) {
	if g == nil || g.cfg.Disabled {
		return
	}
	var steerNote, stopReason string
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	tool := strings.ToLower(strings.TrimSpace(ev.Tool))
	switch ev.Kind {
	case "tool":
		g.lastInput[tool] = normalizeLoopText(ev.Input, 240)
		g.lastOutput[tool] = ""
	case "tool_input":
		if ev.Replace {
			g.lastInput[tool] = normalizeLoopText(ev.Input, 240)
		} else if len(g.lastInput[tool]) < 240 {
			g.lastInput[tool] = normalizeLoopText(g.lastInput[tool]+ev.Input, 240)
		}
	case "tool_output":
		if ev.Replace {
			g.lastOutput[tool] = normalizeLoopText(ev.Text, 200)
		} else if len(g.lastOutput[tool]) < 200 {
			g.lastOutput[tool] = normalizeLoopText(g.lastOutput[tool]+ev.Text, 200)
		}
	case "tool_done":
		if !ev.Failed {
			g.lastSig = ""
			g.streak = 0
			g.steeredCount = 0
			delete(g.lastOutput, tool)
			g.mu.Unlock()
			return
		}
		sig := tool + "\x00" + g.lastInput[tool] + "\x00" + g.lastOutput[tool]
		if sig == g.lastSig {
			g.streak++
		} else {
			g.lastSig = sig
			g.streak = 1
			g.steeredCount = 0
		}
		stopAt := g.cfg.StopAt
		if g.unattended {
			stopAt = g.cfg.UnattendedStopAt
		}
		if stopAt > 0 && g.streak >= stopAt {
			g.stopped = true
			stopReason = fmt.Sprintf("stopped by loop guard after %d consecutive identical failures in %s", g.streak, fallbackToolName(ev.Tool))
		} else if g.cfg.SteerAt > 0 && g.streak >= g.cfg.SteerAt && g.steeredCount == 0 {
			g.steeredCount++
			steerNote = fmt.Sprintf("Loop guard notice: %s has failed %d consecutive times with the same input/error. Stop repeating the exact same call and try a different approach or report the blocker.", fallbackToolName(ev.Tool), g.streak)
		}
	}
	g.mu.Unlock()
	if stopReason != "" && g.onStop != nil {
		g.onStop(stopReason)
	} else if steerNote != "" && g.onSteer != nil {
		g.onSteer(steerNote)
	}
}

func (g *loopGuard) wasStopped() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopped
}

func fallbackToolName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "tool"
	}
	return name
}

func normalizeLoopText(s string, maxLen int) string {
	compact := strings.Join(strings.Fields(strings.ToLower(s)), " ")
	if len(compact) <= maxLen {
		return compact
	}
	return compact[:maxLen]
}
