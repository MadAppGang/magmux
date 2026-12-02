package mux

// The box parse with the cursor known (parseClaudeView) against the parse
// without it (parseClaudeScreen), on every real capture.

import (
	"reflect"
	"testing"
)

// TestCursorKnownChangesNoColourCapture: on the captures Claude drew in colour
// the faint filter already finds every placeholder, so knowing the cursor must
// change nothing on any of their marks.
func TestCursorKnownChangesNoColourCapture(t *testing.T) {
	n := 0
	for _, sc := range []string{"s1-box-history", "s2-permission", "s3-paste", "s4-midturn", "s5-insert-plan", "s6-markdown", "s7-bashmode"} {
		for _, m := range loadClaudeMarks(t, sc) {
			v := replayClaude(t, sc, m.Offset, m.Rows, m.Cols).tailView(0)
			if !v.Cursor.Known {
				continue
			}
			n++
			with, without := parseClaudeView(v), parseClaudeScreen(v.Rows, v.Cols)
			if !reflect.DeepEqual(with, without) {
				t.Errorf("%s/%s: the cursor changed the parse: box %q with it, %q without", sc, m.Label, with.BoxText, without.BoxText)
			}
		}
	}
	if n < 31 {
		t.Errorf("compared %d marks with a known cursor, want every one of the 31+ colour captures", n)
	}
}

// TestNoColorPlaceholderShapeWithTheCursorHome pins the one screen the rule
// cannot tell from a placeholder: typed text of a placeholder's exact shape
// with the cursor moved to its start reads as an empty box. It also pins the
// other side: with the cursor unknown, the unattributed placeholder is text.
func TestNoColorPlaceholderShapeWithTheCursorHome(t *testing.T) {
	v := claudePaneAt(t, "s8-nocolor", "typed-placeholder-shape-cursor-home").tailView(0)
	if !v.Cursor.Known {
		t.Fatalf("the cursor is not known on the replayed screen")
	}
	if got := parseClaudeView(v).BoxText; got != "" {
		t.Errorf("cursor home: BoxText %q, want empty (indistinguishable from the placeholder)", got)
	}
	if got := parseClaudeScreen(v.Rows, v.Cols).BoxText; got != `Try "refactor <filepath>"` {
		t.Errorf("cursor unknown: BoxText %q, want the text as drawn", got)
	}
	for _, label := range []string{"idle-placeholder", "cleared"} {
		v := claudePaneAt(t, "s8-nocolor", label).tailView(0)
		if got := parseClaudeScreen(v.Rows, v.Cols).BoxText; got == "" {
			t.Errorf("%s: with the cursor unknown the unattributed placeholder parsed empty; want it read as text", label)
		}
	}
}

// TestPlaceholderNeedsEveryCondition: the placeholder rule is a conjunction,
// and each condition alone keeps the text.
func TestPlaceholderNeedsEveryCondition(t *testing.T) {
	const text = `Try "fix lint errors"`
	at := viewCursor{Row: 1, Col: 2, Known: true}
	if !placeholderAt(text, at, 0, 2, 2) {
		t.Fatalf("the placeholder at its parked cursor was not recognised")
	}
	if !placeholderAt("Press up to edit queued messages", at, 0, 2, 2) {
		t.Errorf("the queued-message placeholder was not recognised")
	}
	for _, c := range []struct {
		name   string
		text   string
		cur    viewCursor
		bottom int
	}{
		{"cursor unknown", text, viewCursor{Row: 1, Col: 2}, 2},
		{"cursor after the text", text, viewCursor{Row: 1, Col: 2 + len(text), Known: true}, 2},
		{"cursor on another row", text, viewCursor{Row: 3, Col: 2, Known: true}, 2},
		{"a two-row box", text, at, 3},
		{"not a placeholder's shape", "a", at, 2},
		{"a Try prefix with more after the quote", text + " now", at, 2},
	} {
		if placeholderAt(c.text, c.cur, 0, c.bottom, 2) {
			t.Errorf("%s: read as a placeholder", c.name)
		}
	}
}

// TestTailViewCursorIsUnknownWhenHidden: a hidden cursor (DECTCEM) and a
// cursor above the rows a tail read returned are unknown, never row 0.
func TestTailViewCursorIsUnknownWhenHidden(t *testing.T) {
	p := newScrollPane(5, 20)
	feed(p, "\x1b[4;3H")
	if c := p.tailView(0).Cursor; c != (viewCursor{Row: 3, Col: 2, Known: true}) {
		t.Errorf("visible cursor = %+v, want row 3 col 2", c)
	}
	if c := p.tailView(2).Cursor; c != (viewCursor{Row: 0, Col: 2, Known: true}) {
		t.Errorf("tail of 2: cursor = %+v, want row 0 of the tail", c)
	}
	if c := p.tailView(1).Cursor; c.Known {
		t.Errorf("tail of 1: cursor above the tail is %+v, want unknown", c)
	}
	feed(p, "\x1b[?25l")
	if c := p.tailView(0).Cursor; c.Known {
		t.Errorf("hidden cursor is %+v, want unknown", c)
	}
}
