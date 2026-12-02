package mux

// The empty input box under NO_COLOR, pinned on s8-nocolor, a real Claude Code
// 2.1.334 capture taken with NO_COLOR=1. Claude draws its `Try "…"` placeholder
// with no SGR attribute there, so the faint attribute cannot be what tells the
// placeholder from typed text.

import (
	"testing"
	"time"
)

// nocolorScreen is the screen the readiness path parses at a labelled moment
// of s8-nocolor: the replayed pane read through the controller's own read and
// parse (the one CheckBox and InputReadiness use), with a settled terminal.
func nocolorScreen(t *testing.T, label string) claudeScreen {
	t.Helper()
	g, _ := gatedClaudeOn(claudePaneAt(t, "s8-nocolor", label))
	_, sc := g.readiness(time.Now(), ReadinessQuery{Class: ClassSubmit, Types: true}, true)
	return sc
}

func TestNoColorPlaceholderIsAnEmptyBox(t *testing.T) {
	// REGRESSION: under NO_COLOR the unattributed `Try "…"` placeholder parsed as box text, so rule h answered box_not_empty for an empty box forever — Fixed in /dev:fix session dev-fix-20261202-183247-bb56fb17
	for _, label := range []string{"idle-placeholder", "cleared"} {
		sc := nocolorScreen(t, label)
		if !sc.BoxVisible {
			t.Fatalf("%s: no input box parsed", label)
		}
		if sc.BoxText != "" || sc.BoxKey != "" {
			t.Errorf("%s: BoxText %q (key %q), want an empty box: the placeholder is not text", label, sc.BoxText, sc.BoxKey)
		}
		// The capture was recorded with vim editing mode on, so on the full
		// pipeline rule d (vim_mode) answers before rule h. Rule h is asked of
		// the same parsed screen with that footer set aside.
		sc.Insert = false
		now := time.Now()
		old := now.Add(-time.Minute)
		r := decideReadiness(readinessInput{
			now: now, tt: ttyState{Raw: true, ChangedAt: old, FirstRawAt: old, SawReset: true, SampledAt: now},
			sc: sc, everReady: true, boxSince: old, bracketPaste: true,
			q: ReadinessQuery{Class: ClassSubmit, Types: true},
		})
		if !r.Ready || r.Reason != "" {
			t.Errorf("%s: readiness with Types = ready %v, reason %q (%s); want ready: the box is empty", label, r.Ready, r.Reason, r.Detail)
		}
		if r.BoxHasText {
			t.Errorf("%s: readiness reports BoxHasText for an empty box", label)
		}
	}
}

func TestNoColorTypedTextIsStillText(t *testing.T) {
	// REGRESSION: the NO_COLOR placeholder rule must not swallow real typed text, a prompt shaped like a placeholder included — Fixed in /dev:fix session dev-fix-20261202-183247-bb56fb17
	for _, c := range []struct{ label, want string }{
		{"typed-placeholder-shape", `Try "refactor <filepath>"`},
		{"typed", "say only the word PONG"},
	} {
		if got := nocolorScreen(t, c.label).BoxText; got != c.want {
			t.Errorf("%s: BoxText %q, want %q", c.label, got, c.want)
		}
	}
	if got := nocolorScreen(t, "after-turn").BoxText; got != "" {
		t.Errorf("after-turn: BoxText %q, want empty", got)
	}
}
