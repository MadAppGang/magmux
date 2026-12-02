package mux

// The empty input box under Claude Code's own FAKE cursor, pinned on two real
// Claude Code 2.1.334 captures. Without a native cursor Claude hides the
// terminal's (DECTCEM) and draws one itself as an INVERSE cell: on an empty
// box with a placeholder, the placeholder's first rune is inverse and the rest
// faint, so the faint filter keeps the first rune and the cursor is unknown.
//
//   - s9-fakecursor: the placeholder `Try "how does <filepath> work?"` drawn
//     that way, 120x24, the screen a real send was refused on.
//   - s10-fakecursor-typed: the same fake cursor with the placeholder hidden,
//     so an empty box is an inverse space, plus typed text with the cursor
//     after it, at its start and inside it: the negative controls.

import (
	"strings"
	"testing"
	"time"
)

// fakeCursorScreen is the screen the readiness path parses at a labelled
// moment of a capture: the replayed pane read through the controller's own
// read and parse (the one CheckBox and InputReadiness use), with a settled
// terminal.
func fakeCursorScreen(t *testing.T, scenario, label string) claudeScreen {
	t.Helper()
	g, _ := gatedClaudeOn(claudePaneAt(t, scenario, label))
	_, sc := g.readiness(time.Now(), ReadinessQuery{Class: ClassSubmit, Types: true}, true)
	return sc
}

func TestFakeCursorPlaceholderIsAnEmptyBox(t *testing.T) {
	// REGRESSION: under Claude's fake cursor the placeholder's inverse first rune survived the faint filter, so the empty box read as "T" and rule h answered box_not_empty forever
	for _, label := range []string{"idle-placeholder", "refused"} {
		v := claudePaneAt(t, "s9-fakecursor", label).tailView(0)
		if v.Cursor.Known {
			t.Errorf("%s: the cursor is known on the replayed screen; Claude hid it, so the rule under test must not need it", label)
		}
		sc := fakeCursorScreen(t, "s9-fakecursor", label)
		if sc.Insert {
			t.Fatalf("%s: an -- INSERT -- footer parsed; the capture has no vim mode", label)
		}
		wantEmptyAndReady(t, "s9-fakecursor/"+label, sc)
	}
}

// readyWithTypes asks rule h of a parsed screen: every earlier rule is
// settled (raw terminal, boot over, box long visible), so the box's content is
// the only thing left to decide.
func readyWithTypes(sc claudeScreen) InputReadiness {
	now := time.Now()
	old := now.Add(-time.Minute)
	return decideReadiness(readinessInput{
		now: now, tt: ttyState{Raw: true, ChangedAt: old, FirstRawAt: old, SawReset: true, SampledAt: now},
		sc: sc, everReady: true, boxSince: old, bracketPaste: true,
		q: ReadinessQuery{Class: ClassSubmit, Types: true},
	})
}

func wantEmptyAndReady(t *testing.T, name string, sc claudeScreen) {
	t.Helper()
	if !sc.BoxVisible {
		t.Fatalf("%s: no input box parsed", name)
	}
	if sc.BoxText != "" || sc.BoxKey != "" {
		t.Errorf("%s: BoxText %q (key %q), want an empty box: the placeholder is not text", name, sc.BoxText, sc.BoxKey)
	}
	r := readyWithTypes(sc)
	if !r.Ready || r.Reason != "" {
		t.Errorf("%s: readiness with Types = ready %v, reason %q (%s); want ready: the box is empty", name, r.Ready, r.Reason, r.Detail)
	}
	if r.BoxHasText {
		t.Errorf("%s: readiness reports BoxHasText for an empty box", name)
	}
}

func wantRefusedAsText(t *testing.T, name string, sc claudeScreen) {
	t.Helper()
	r := readyWithTypes(sc)
	if r.Ready || r.Reason != "box_not_empty" || !r.BoxHasText {
		t.Errorf("%s: readiness with Types = ready %v, reason %q, BoxHasText %v (box %q); want box_not_empty: the box holds typed text",
			name, r.Ready, r.Reason, r.BoxHasText, sc.BoxText)
	}
}

// TestFakeCursorTypedTextIsStillRefused: a box whose first rune is inverse
// (the fake cursor at the text's start, or inside it) and whose rest is NOT
// faint is typed text, and a typing send into it is refused.
func TestFakeCursorTypedTextIsStillRefused(t *testing.T) {
	// REGRESSION: the fake-cursor placeholder rule must not turn a typed box with the cursor at or inside its text into an empty one
	for _, label := range []string{"typed-placeholder-shape-cursor-home", "typed-cursor-inside", "typed-placeholder-shape", "typed"} {
		sc := fakeCursorScreen(t, "s10-fakecursor-typed", label)
		if sc.Insert {
			t.Fatalf("%s: an -- INSERT -- footer parsed; the capture has no vim mode", label)
		}
		wantRefusedAsText(t, "s10-fakecursor-typed/"+label, sc)
	}
}

// TestNativeCursorPlaceholdersStillAccepted: the two placeholder forms a
// native cursor produces — faint text (s1), and under NO_COLOR unattributed
// text with the cursor parked at its start (s8) — still read as an empty box.
func TestNativeCursorPlaceholdersStillAccepted(t *testing.T) {
	g, _ := gatedClaudeOn(claudePaneAt(t, "s1-box-history", "empty-box-placeholder"))
	_, sc := g.readiness(time.Now(), ReadinessQuery{Class: ClassSubmit, Types: true}, true)
	wantEmptyAndReady(t, "s1-box-history/empty-box-placeholder", sc)

	for _, label := range []string{"idle-placeholder", "cleared"} {
		sc := nocolorScreen(t, label)
		sc.Insert = false // vim mode was on for s8; rule h is what is asked
		wantEmptyAndReady(t, "s8-nocolor/"+label, sc)
	}

	// The one screen the cursor rule cannot tell from a placeholder still
	// reads as it is pinned in TestNoColorPlaceholderShapeWithTheCursorHome:
	// empty with the cursor known, the text with it unknown.
	v := claudePaneAt(t, "s8-nocolor", "typed-placeholder-shape-cursor-home").tailView(0)
	if got := parseClaudeView(v).BoxText; got != "" {
		t.Errorf("s8 cursor home, cursor known: BoxText %q, want empty", got)
	}
	if got := parseClaudeScreen(v.Rows, v.Cols).BoxText; got != `Try "refactor <filepath>"` {
		t.Errorf("s8 cursor home, cursor unknown: BoxText %q, want the text as drawn", got)
	}
}

// seg is one run of a synthetic row: its text and its two attributes.
type seg struct {
	text         string
	faint, inver bool
}

// segRow builds a styledRow the way tailView does: one flag of each kind per
// rune.
func segRow(segs ...seg) styledRow {
	var r styledRow
	for _, s := range segs {
		for range s.text {
			r.Faint = append(r.Faint, s.faint)
			r.Inverse = append(r.Inverse, s.inver)
		}
		r.Text += s.text
	}
	return r
}

// boxScreen is a box whose rows between the two rules are the given ones.
func boxScreen(box ...styledRow) []styledRow {
	rule := segRow(seg{text: strings.Repeat("─", 40)})
	rows := []styledRow{rule}
	rows = append(rows, box...)
	return append(rows, rule)
}

// TestFakeCursorPlaceholderRule pins the rule on synthetic rows, one condition
// at a time. The prompt is `❯` + NBSP, as Claude draws the box.
func TestFakeCursorPlaceholderRule(t *testing.T) {
	glyph := seg{text: "❯ "}
	for _, c := range []struct {
		name    string
		rows    []styledRow
		want    string // BoxText
		refused bool   // a typing send is refused box_not_empty
	}{
		{"inverse first rune, faint rest: the placeholder",
			boxScreen(segRow(glyph, seg{text: "T", inver: true}, seg{text: `ry "x"`, faint: true})), "", false},
		{"inverse first rune, faint rest with a plain space in it",
			boxScreen(segRow(glyph, seg{text: "T", inver: true}, seg{text: "ry", faint: true}, seg{text: " "}, seg{text: `"x"`, faint: true})), "", false},
		{"inverse first rune, rest NOT faint: typed text, cursor home",
			boxScreen(segRow(glyph, seg{text: "T", inver: true}, seg{text: `ry "x"`})), `Try "x"`, true},
		{"one inverse rune alone: a typed one-rune box, cursor home",
			boxScreen(segRow(glyph, seg{text: "T", inver: true})), "T", true},
		{"faint rest without an inverse first rune: the faint filter's answer, unchanged",
			boxScreen(segRow(glyph, seg{text: "T"}, seg{text: `ry "x"`, faint: true})), "T", true},
		{"an inverse SPACE before faint text: not the shape, and the faint filter empties it",
			boxScreen(segRow(glyph, seg{text: " ", inver: true}, seg{text: `Try "x"`, faint: true})), "", false},
		{"inverse first rune, faint rest, but a two-row box",
			boxScreen(segRow(glyph, seg{text: "T", inver: true}, seg{text: `ry "x"`, faint: true}), segRow(seg{text: "  more"})), "T\nmore", true},
		{"typed text with the fake cursor after it",
			boxScreen(segRow(glyph, seg{text: `Try "x"`}, seg{text: " ", inver: true})), `Try "x"`, true},
		{"the queued placeholder under the fake cursor",
			boxScreen(segRow(glyph, seg{text: "P", inver: true}, seg{text: "ress up to edit queued messages", faint: true})), "", false},
		{"bash mode: the `!` glyph, inverse first rune, faint rest",
			boxScreen(segRow(seg{text: strings.Replace(glyph.text, "❯", "!", 1)}, seg{text: "T", inver: true}, seg{text: `ry "x"`, faint: true})), "", false},
		{"a wide first rune, inverse, faint rest: the rule counts runes, not columns",
			boxScreen(segRow(glyph, seg{text: "你", inver: true}, seg{text: "好吗", faint: true})), "", false},
		{"no inverse flags at all (a row built without them): never the shape",
			boxScreen(styledRow{Text: segRow(glyph).Text + "Try", Faint: []bool{false, false, false, true, true}}), "T", true},
		// The one typed box the rule cannot tell from a placeholder: ONE typed
		// rune with the fake cursor moved onto it, and faint text Claude draws
		// after it on the same row. It reads EMPTY. That fails safe: the send
		// types into it, the pre-Enter verify sees the old rune plus the new
		// text, never what was typed, and Enter is withheld.
		{"one typed rune under the fake cursor with faint text after it: reads empty",
			boxScreen(segRow(glyph, seg{text: "r", inver: true}, seg{text: "un the tests", faint: true})), "", false},
	} {
		sc := parseClaudeScreen(c.rows, 40)
		if !sc.BoxVisible {
			t.Fatalf("%s: no input box parsed", c.name)
		}
		if sc.BoxText != c.want {
			t.Errorf("%s: BoxText %q, want %q", c.name, sc.BoxText, c.want)
		}
		if c.refused {
			wantRefusedAsText(t, c.name, sc)
		} else if r := readyWithTypes(sc); !r.Ready {
			t.Errorf("%s: readiness with Types = %q (%s), want ready", c.name, r.Reason, r.Detail)
		}
	}
}

func TestFakeCursorTypedTextIsStillText(t *testing.T) {
	// REGRESSION: the fake-cursor placeholder rule must not swallow real typed text, a prompt shaped like a placeholder with the cursor at its start included
	for _, c := range []struct{ label, want string }{
		{"idle-placeholder", ""},
		{"typed-placeholder-shape", `Try "refactor <filepath>"`},
		{"typed-placeholder-shape-cursor-home", `Try "refactor <filepath>"`},
		{"cleared", ""},
		{"typed", "say only the word PONG"},
		{"typed-cursor-inside", "say only the word PONG"},
	} {
		sc := fakeCursorScreen(t, "s10-fakecursor-typed", c.label)
		if !sc.BoxVisible {
			t.Fatalf("%s: no input box parsed", c.label)
		}
		if sc.BoxText != c.want {
			t.Errorf("%s: BoxText %q, want %q", c.label, sc.BoxText, c.want)
		}
	}
}
