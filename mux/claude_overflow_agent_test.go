package mux

// A scrolled input box whose top rule also carries a name. When the session
// runs an agent (or was given a name), Claude Code writes that name into the
// box's top rule, closed by one dash: `─── ↑ 8 more ───…─── Explore ─`. In a
// narrow pane no dash is left between the label and the name. The screens are
// the real captures s13-overflow-agent and s14-overflow-agent-narrow (Claude
// Code 2.1.358); the refusals are hand-made rows that only resemble that rule.

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAScrolledBoxUnderANamedRuleParses(t *testing.T) {
	// REGRESSION: a `↑ N more` top rule that also carried the agent's name was not read as a box rule, so the scrolled box was read as no box at all.
	const agent, narrow = "s13-overflow-agent", "s14-overflow-agent-narrow"
	for _, c := range []struct {
		scenario, label string
		above, below    int
		text            string
	}{
		{agent, "typed-fits", 0, 0, overflowText(0)}, // the control: the named rule of a box that is not scrolled
		{agent, "overflow-early", 8, 0, overflowWindow(6, 8)},
		{agent, "overflow-end", 30, 0, overflowWindow(28, 30)},
		{agent, "cursor-up", 7, 23, overflowWindow(5, 7)},
		{narrow, "overflow", 5, 0, "six\nseven\neight"},
	} {
		t.Run(c.scenario+"/"+c.label, func(t *testing.T) {
			sc := claudeScreenAt(t, c.scenario, c.label)
			if !sc.BoxVisible {
				t.Fatal("no box; it is on screen under a rule that carries a name")
			}
			if sc.BoxAbove != c.above || sc.BoxBelow != c.below {
				t.Errorf("BoxAbove %d BoxBelow %d, want %d and %d", sc.BoxAbove, sc.BoxBelow, c.above, c.below)
			}
			if sc.BoxKey != inputKey(c.text) {
				t.Errorf("BoxText %q, want %q", sc.BoxText, c.text)
			}
		})
	}
}

func TestAScrolledBoxUnderANamedRuleIsChecked(t *testing.T) {
	// REGRESSION: the gate answered no_input_box for a scrolled box whose top rule carried a name, so a correct typed text could never be verified.
	for _, c := range []struct {
		name, label string
		n           int
		verdict     BoxVerdict
		verified    string
	}{
		{"the text whose end is on screen", "overflow-early", 8, BoxVerified, scrolledTail},
		{"one item more", "overflow-early", 9, BoxMismatch, ""},
		{"one item fewer", "overflow-early", 7, BoxMismatch, ""},
		{"rows hidden below", "cursor-up", 30, BoxMismatch, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, _ := gatedClaudeOn(claudePaneAt(t, "s13-overflow-agent", c.label))
			chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(c.n), Pre: plainPre(t)})
			if !chk.Readiness.Ready {
				t.Fatalf("not ready (%s: %s); the box is on screen", chk.Readiness.Reason, chk.Readiness.Detail)
			}
			if chk.Verdict != c.verdict || chk.Verified != c.verified {
				t.Errorf("verdict %v verified %q (%s), want %v %q", chk.Verdict, chk.Verified, chk.Detail, c.verdict, c.verified)
			}
		})
	}
}

// ruleRow is start and end with dashes between them, cols runes wide.
func ruleRow(start, end string, cols int) string {
	return start + strings.Repeat("─", cols-utf8.RuneCountInString(start+end)) + end
}

func TestRowsThatOnlyResembleANamedRuleAreNoBox(t *testing.T) {
	// A row that is not Claude Code's own rule must not open a box over the indented rows below it.
	const cols = 40
	cont := []string{"  six", "  seven", "  eight"}
	named := ruleRow("─── ↑ 5 more ", " Explore ─", cols)
	for _, c := range []struct {
		name string
		top  []string
	}{
		{"no closing dash", []string{ruleRow("─── ↑ 5 more ", " Explore", cols)}},
		{"prose after the label", []string{"─── ↑ 5 more lines of output were hidden"}},
		{"does not fill the pane", []string{"─── ↑ 5 more ─ Explore ─"}},
		{"indented", []string{ruleRow("  ─── ↑ 5 more ", " Explore ─", cols)}},
		{"no number", []string{ruleRow("─── ↑ more ", " Explore ─", cols)}},
		{"an assistant row before the indented rows", []string{named, "⏺ text"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := append([]string{"⏺ earlier output"}, c.top...)
			lines = append(append(lines, cont...), strings.Repeat("─", cols), "  ⏵⏵ auto mode on")
			if sc := parseClaudeScreen(textRows(lines), cols); sc.BoxVisible {
				t.Errorf("a box was read (above %d, text %q) under %q", sc.BoxAbove, sc.BoxText, c.top)
			}
		})
	}
}

func TestTheBoxAtTheBottomWinsOverANamedRuleInTheConversation(t *testing.T) {
	// The conversation can quote a whole scrolled box; the live one is the lowest.
	const cols = 40
	rule := strings.Repeat("─", cols)
	sc := parseClaudeScreen(textRows([]string{
		ruleRow("─── ↑ 5 more ", " Explore ─", cols),
		"  six", "  seven", "  eight",
		rule,
		"",
		rule,
		"❯ hello",
		rule,
		"  ⏵⏵ auto mode on",
	}), cols)
	if !sc.BoxVisible || sc.BoxText != "hello" || sc.BoxAbove != 0 || sc.BoxBelow != 0 {
		t.Errorf("BoxVisible=%v BoxText=%q BoxAbove=%d BoxBelow=%d, want the ordinary box holding hello",
			sc.BoxVisible, sc.BoxText, sc.BoxAbove, sc.BoxBelow)
	}
}
