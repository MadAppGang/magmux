package mux

// A typed text taller than the space Claude Code gives its input box: the
// FULLSCREEN renderer caps the box and scrolls it internally under a
// `─── ↑ N more ───` top rule, so the `❯` row is hidden above the visible
// window; the INLINE renderer lets the box grow past the viewport, so its top
// rule and `❯` row scroll into the pane's scrollback. The screens are the real
// captures s11-overflow-fullscreen and s12-overflow-inline (Claude Code
// 2.1.329), and the delivery test draws the same two shapes from the bytes
// the child received.

import (
	"fmt"
	"strings"
	"testing"
)

// overflowHead is the first part of what s11 and s12 typed (no Enter).
const overflowHead = "Context: our tool talks to local model servers (LM Studio and Ollama). Today the LM Studio window is fixed at 64,000 tokens and I cannot change it from the command line.\nWork in this order."

// overflowItem is the i-th numbered line s11 and s12 typed after the head.
func overflowItem(i int) string {
	return fmt.Sprintf("%d. Step number %d: explore first, with subagents, then report what you found for item %d.", i, i, i)
}

// overflowText is the head plus items 1..n, one per line: typed-fits is n=0,
// overflow-early n=8, overflow-end and cursor-up n=30.
func overflowText(n int) string {
	var b strings.Builder
	b.WriteString(overflowHead)
	for i := 1; i <= n; i++ {
		b.WriteString("\n" + overflowItem(i))
	}
	return b.String()
}

// overflowWindow is items from..to, one per line: the visible rows of a box
// scrolled past its top.
func overflowWindow(from, to int) string {
	var lines []string
	for i := from; i <= to; i++ {
		lines = append(lines, overflowItem(i))
	}
	return strings.Join(lines, "\n")
}

// scrolledTail is the verified kind a box scrolled past its top verifies as:
// only its visible end could be compared.
const scrolledTail = "scrolled_tail"

func TestAFullscreenBoxScrolledPastItsTopIsChecked(t *testing.T) {
	// REGRESSION: a box whose `❯` row was hidden above a `↑ N more` rule was read as no box at all, so a correct typed text could never be verified.
	for _, c := range []struct {
		label string
		n     int
	}{{"overflow-early", 8}, {"overflow-end", 30}} {
		p := claudePaneAt(t, "s11-overflow-fullscreen", c.label)
		g, _ := gatedClaudeOn(p)
		chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(c.n), Pre: plainPre(t)})
		if !chk.Readiness.Ready {
			t.Errorf("%s: not ready (%s: %s); the box is on screen, scrolled past its top", c.label, chk.Readiness.Reason, chk.Readiness.Detail)
			continue
		}
		if chk.Verdict != BoxVerified || chk.Verified != scrolledTail {
			t.Errorf("%s: verdict %v verified %q (%s), want verified %q", c.label, chk.Verdict, chk.Verified, chk.Detail, scrolledTail)
		}
	}
}

func TestAFullscreenBoxScrolledPastItsTopRefusesAWrongTail(t *testing.T) {
	// REGRESSION: once a scrolled box is read, its visible end must still be compared: a text whose end is not on screen is a mismatch, never verified.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-early")
	g, _ := gatedClaudeOn(p)
	for _, exact := range []string{overflowText(9), overflowText(7), overflowHead} {
		chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: exact, Pre: plainPre(t)})
		if chk.Readiness.Ready && chk.Verdict == BoxVerified {
			t.Errorf("Exact of %d bytes verified %q against a window showing items 6-8", len(exact), chk.Verified)
		}
	}
}

func TestAFullscreenBoxWithRowsHiddenBelowIsNeverVerified(t *testing.T) {
	// REGRESSION: a box scrolled so its END is hidden under a `↓ N more` rule shows nothing that proves the last write landed, so it must not verify.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "cursor-up")
	g, _ := gatedClaudeOn(p)
	chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(30)})
	if !chk.Readiness.Ready {
		t.Fatalf("not ready (%s: %s); the box is on screen, scrolled both ways", chk.Readiness.Reason, chk.Readiness.Detail)
	}
	if chk.Verdict != BoxMismatch {
		t.Errorf("verdict %v verified %q, want a mismatch: the end of the text is below the window", chk.Verdict, chk.Verified)
	}
}

func TestAnInlineBoxRunningOffTheTopIsReadFromScrollback(t *testing.T) {
	// REGRESSION: a box whose top rule and `❯` row had scrolled into the pane's scrollback was read as no box at all, though every row of it was still in the pane.
	p := claudePaneAt(t, "s12-overflow-inline", "overflow-end")
	g, _ := gatedClaudeOn(p)
	chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(30)})
	if !chk.Readiness.Ready {
		t.Fatalf("not ready (%s: %s); the box's top is in scrollback", chk.Readiness.Reason, chk.Readiness.Detail)
	}
	if chk.Verdict != BoxVerified || chk.Verified != verifiedExact {
		t.Errorf("verdict %v verified %q (%s), want verified exact: scrollback holds the whole box", chk.Verdict, chk.Verified, chk.Detail)
	}
	if chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(29)}); chk.Verdict == BoxVerified {
		t.Errorf("a text one item short verified %q against the whole box", chk.Verified)
	}
}

func TestOverflowCapturesThatFitAreUnchanged(t *testing.T) {
	// The control: the same text BEFORE it outgrew the box verifies exactly, on both renderers.
	for _, c := range []struct {
		scenario, label string
		n               int
	}{
		{"s11-overflow-fullscreen", "typed-fits", 0},
		{"s12-overflow-inline", "typed-fits", 0},
		{"s12-overflow-inline", "overflow-early", 8},
	} {
		p := claudePaneAt(t, c.scenario, c.label)
		g, _ := gatedClaudeOn(p)
		chk := g.CheckBox(BoxExpect{Class: ClassType, TypedText: true, Exact: overflowText(c.n)})
		if !chk.Readiness.Ready || chk.Verdict != BoxVerified || chk.Verified != verifiedExact {
			t.Errorf("%s/%s: %+v, want ready and verified exact", c.scenario, c.label, chk)
		}
	}
}

// ── the delivery ────────────────────────────────────────────────────────────

// overflowDrawer redraws a pane from the bytes the child received, as Claude
// Code draws its box: a banner, the box at the bottom, a footer. capped is
// the fullscreen renderer (the box shows at most capRows rows and scrolls
// internally under a `↑ N more` rule); otherwise the inline renderer (the box
// grows and its top scrolls into the pane's scrollback). name is the agent or
// session name the top rule ends in, scrolled or not; "" draws a plain rule.
type overflowDrawer struct {
	rows, cols int
	capped     bool
	capRows    int
	name       string
}

func (d overflowDrawer) boxRows(text string) []string {
	if text == "" {
		return []string{"❯ \x1b[2m" + idlePlaceholder + "\x1b[22m"}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		rs := []rune(line)
		for first := true; first || len(rs) > 0; first = false {
			n := min(len(rs), d.cols-2)
			lead := "  "
			if len(out) == 0 {
				lead = "❯ "
			}
			out = append(out, lead+string(rs[:n]))
			rs = rs[n:]
		}
	}
	return out
}

func (d overflowDrawer) draw(text string) *Pane {
	rule := strings.Repeat("─", d.cols)
	box := d.boxRows(text)
	label, end := "", ""
	if d.name != "" {
		end = " " + d.name + " ─"
	}
	if d.capped && len(box) > d.capRows {
		label = fmt.Sprintf("─── ↑ %d more ", len(box)-d.capRows)
		box = box[len(box)-d.capRows:]
	}
	top := label + strings.Repeat("─", d.cols-len([]rune(label+end))) + end
	tail := append(append([]string{top}, box...), rule, "  ⏵⏵ auto mode on (shift+tab to cycle)")
	lines := append([]string(nil), claudeBanner...)
	for len(lines)+len(tail) < d.rows {
		lines = append(lines, "")
	}
	lines = append(lines, tail...)
	p := newScrollPane(d.rows, d.cols)
	feed(p, "\x1b[H\x1b[2J"+strings.Join(lines, "\r\n"))
	return p
}

func TestATypedSendWhoseBoxOverflowsTypesEveryWrite(t *testing.T) {
	// REGRESSION: a gated typed send stopped with no_input_box once its text outgrew the input box, though Claude Code was drawing every byte it received.
	text := overflowText(12)
	for _, c := range []struct {
		name     string
		d        overflowDrawer
		verified string
	}{
		{"fits", overflowDrawer{rows: 40, cols: 120, capped: true, capRows: 30}, verifiedExact}, // the control: never overflows
		{"fullscreen", overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}, scrolledTail},
		{"fullscreen, agent", overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3, name: "Explore"}, scrolledTail},
		{"inline", overflowDrawer{rows: 15, cols: 120}, verifiedExact},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := c.d.draw("")
			m, s, log := claudeMux(t, p)
			redraw := func(int) { setScreen(p, c.d.draw(log.String())) }
			s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

			o := runSend(t, m, sendRequest{mode: sendTyped, text: text, readyTimeoutMs: 5000})

			if got := log.settle(); got != text {
				t.Errorf("the child received %d of %d bytes; want the text once, every write", len(got), len(text))
			}
			if o.err != nil {
				t.Fatalf("send: %v", o.err)
			}
			if o.rep.writes == 0 || o.rep.writes != o.rep.writesTotal {
				t.Errorf("writes %d of %d (stopped %q), want every write", o.rep.writes, o.rep.writesTotal, o.rep.stopped)
			}
			if o.rep.verified != c.verified {
				t.Errorf("verified %q, want %q", o.rep.verified, c.verified)
			}
		})
	}
}
