package mux

// The parser's side of an input box taller than the space Claude Code gives
// it (inputgate_overflow_test.go has the controller and delivery side): the
// fullscreen renderer's `↑ N more` / `↓ M more` rules, the inline renderer's
// box read back out of scrollback, and the comparisons that must treat a
// scrolled box as a window onto the text rather than the whole of it.

import (
	"strings"
	"testing"
)

func TestAFullscreenBoxScrolledPastItsTopParses(t *testing.T) {
	// REGRESSION: a box whose `❯` row was hidden above a `↑ N more` top rule parsed as no box.
	for _, c := range []struct {
		label        string
		above, below int
		from, to, n  int
	}{
		{"overflow-early", 8, 0, 6, 8, 8},
		{"overflow-end", 30, 0, 28, 30, 30},
		{"cursor-up", 19, 11, 17, 19, 30},
	} {
		sc := claudeScreenAt(t, "s11-overflow-fullscreen", c.label)
		if !sc.BoxVisible {
			t.Errorf("%s: no box", c.label)
			continue
		}
		if sc.BoxAbove != c.above || sc.BoxBelow != c.below {
			t.Errorf("%s: BoxAbove %d BoxBelow %d, want %d and %d", c.label, sc.BoxAbove, sc.BoxBelow, c.above, c.below)
		}
		if want := inputKey(overflowWindow(c.from, c.to)); sc.BoxKey != want {
			t.Errorf("%s: BoxKey %q, want the visible rows' key %q", c.label, sc.BoxKey, want)
		}
		if sc.BoxShell {
			t.Errorf("%s: BoxShell; the glyph is hidden above the window, so bash mode is unknowable", c.label)
		}
		full := inputKey(overflowText(c.n))
		if c.below == 0 && !strings.HasSuffix(full, sc.BoxKey) {
			t.Errorf("%s: the window's key is not the end of what was typed", c.label)
		}
		if c.below > 0 && (strings.HasSuffix(full, sc.BoxKey) || !strings.Contains(full, sc.BoxKey)) {
			t.Errorf("%s: the window's key should sit inside what was typed and not at its end", c.label)
		}
	}
	sc := claudeScreenAt(t, "s11-overflow-fullscreen", "typed-fits")
	if !sc.BoxVisible || sc.BoxAbove != 0 || sc.BoxBelow != 0 || sc.BoxKey != inputKey(overflowText(0)) {
		t.Errorf("typed-fits: BoxVisible=%v BoxAbove=%d BoxBelow=%d BoxText=%q, want the whole head and nothing scrolled",
			sc.BoxVisible, sc.BoxAbove, sc.BoxBelow, sc.BoxText)
	}
}

func TestAScrolledBoxIsNeverAPlaceholder(t *testing.T) {
	// The placeholder rules read the `❯` row; a window without it must keep its text whatever the cursor says.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-early")
	v := p.tailView(0)
	for _, row := range []int{10, 11, 12} {
		v.Cursor = viewCursor{Row: row, Col: 2, Known: true}
		if sc := parseClaudeView(v); sc.BoxText == "" {
			t.Errorf("cursor on row %d: the scrolled box read empty", row)
		}
	}
}

func TestAnInlineBoxRunningOffTheTopParsesFromScrollback(t *testing.T) {
	// REGRESSION: the viewport of an inline box taller than the pane holds only continuation rows, so the box must be read with the scrollback above it.
	p := claudePaneAt(t, "s12-overflow-inline", "overflow-end")
	if sc := parseClaudeView(p.tailView(0)); sc.BoxVisible {
		t.Fatalf("the viewport alone parsed a box (%q); the re-read is what must find it", sc.BoxText)
	}
	c, _ := gatedClaudeOn(p)
	v := c.screenView()
	if v.Live <= 0 {
		t.Errorf("Live = %d, want the scrollback rows read above the viewport counted", v.Live)
	}
	if v.Live+15 != len(v.Rows) {
		t.Errorf("Live %d + 15 viewport rows != %d rows read", v.Live, len(v.Rows))
	}
	sc := parseClaudeView(v)
	if !sc.BoxVisible {
		t.Fatalf("no box in the view with scrollback")
	}
	if sc.BoxKey != inputKey(overflowText(30)) {
		t.Errorf("BoxText %q, want the whole typed text", sc.BoxText)
	}
	if sc.BoxAbove != 0 || sc.BoxBelow != 0 {
		t.Errorf("BoxAbove %d BoxBelow %d, want 0: the whole box was read", sc.BoxAbove, sc.BoxBelow)
	}
	if len(sc.Prompts) != 0 || len(sc.conv) != 0 || sc.Working {
		t.Errorf("Prompts %v conv %d rows Working %v: a box that fills the viewport leaves no conversation",
			promptKeys(sc.Prompts), len(sc.conv), sc.Working)
	}

	// A box that fits takes the viewport read: no history rows.
	q := claudePaneAt(t, "s12-overflow-inline", "typed-fits")
	cq, _ := gatedClaudeOn(q)
	if v := cq.screenView(); v.Live != 0 {
		t.Errorf("typed-fits: Live = %d, want the viewport alone", v.Live)
	}
}

func TestTailViewHistoryIsBoundedAndKeepsTheCursorOnItsRow(t *testing.T) {
	// The scrollback re-read takes at most the rows it is asked for and moves the cursor down by the rows it added.
	p := claudePaneAt(t, "s12-overflow-inline", "overflow-end")
	live := p.tailView(0)
	v := p.tailViewHistory(5)
	if v.Live != 5 || len(v.Rows) != 5+len(live.Rows) {
		t.Fatalf("Live %d with %d rows, want 5 history rows over the %d live ones", v.Live, len(v.Rows), len(live.Rows))
	}
	for i, r := range live.Rows {
		if v.Rows[5+i].Text != r.Text {
			t.Errorf("row %d of the live part differs from the viewport", i)
		}
	}
	if live.Cursor.Known && (v.Cursor.Row != live.Cursor.Row+5 || v.Cursor.Col != live.Cursor.Col) {
		t.Errorf("cursor %+v, want the viewport's %+v moved down 5 rows", v.Cursor, live.Cursor)
	}
}

func TestJudgeBoxComparesAScrolledWindowWithTheEndOfTheText(t *testing.T) {
	// REGRESSION: a scrolled box's visible window must verify only as the end of what was typed, and say it compared only that.
	early := claudeScreenAt(t, "s11-overflow-fullscreen", "overflow-early")
	for _, c := range []struct {
		name     string
		exact    string
		verdict  BoxVerdict
		verified string
	}{
		{"the text whose end is on screen", overflowText(8), BoxVerified, verifiedScrolledTail},
		{"one item more", overflowText(9), BoxMismatch, ""},
		{"one item fewer", overflowText(7), BoxMismatch, ""},
		{"text hidden above differs (the documented limit)", "something else entirely\n" + overflowWindow(1, 8), BoxVerified, verifiedScrolledTail},
	} {
		v, verified, _, detail := judgeBox(early, BoxExpect{Class: ClassType, TypedText: true, Exact: c.exact, Pre: plainPre(t)})
		if v != c.verdict || verified != c.verified {
			t.Errorf("%s: %v %q (%s), want %v %q", c.name, v, verified, detail, c.verdict, c.verified)
		}
	}
	up := claudeScreenAt(t, "s11-overflow-fullscreen", "cursor-up")
	if v, verified, _, detail := judgeBox(up, BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(30)}); v != BoxMismatch {
		t.Errorf("rows hidden below: %v %q, want a mismatch", v, verified)
	} else if !strings.Contains(detail, "11") {
		t.Errorf("rows hidden below: detail %q does not name the hidden rows", detail)
	}
}

func TestCheckBoxSaysWhenTheBoxIsAWindow(t *testing.T) {
	// The settle and resume waits must know a box is a window before comparing it as a prefix.
	for _, c := range []struct {
		label    string
		n        int
		scrolled bool
	}{{"typed-fits", 0, false}, {"overflow-early", 8, true}} {
		p := claudePaneAt(t, "s11-overflow-fullscreen", c.label)
		g, _ := gatedClaudeOn(p)
		if chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(c.n)}); chk.Scrolled != c.scrolled {
			t.Errorf("%s: Scrolled %v, want %v", c.label, chk.Scrolled, c.scrolled)
		}
	}
}

func TestBoxBehindWindow(t *testing.T) {
	// REGRESSION: a scrolled window is not a prefix of the text, so "the reader is behind" must be judged by where the window sits inside what was written.
	written := overflowText(12)
	for _, c := range []struct {
		name   string
		box    string
		behind bool
	}{
		{"a window ending before the last write", inputKey(overflowWindow(6, 8)), true},
		{"a window ending inside the head", inputKey("Work in this order."), true},
		{"the window at the end", inputKey(overflowWindow(10, 12)), false},
		{"a window not in the text", inputKey(overflowWindow(6, 8) + " extra"), false},
		{"an empty window", "", false},
	} {
		if got := boxBehindWindow(c.box, written); got != c.behind {
			t.Errorf("%s: boxBehindWindow = %v, want %v", c.name, got, c.behind)
		}
	}
}
