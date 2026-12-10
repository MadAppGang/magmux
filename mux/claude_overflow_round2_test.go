package mux

// More edges of a box scrolled past its top. A window shows only the END of
// the text, so it cannot tell a write drawn in full from one drawn in part
// when the text repeats, acceptance must match the whole prompt and never a
// prefix of it, "still in the box" is the whole window state and not only
// its visible rows, a `!` typed into an empty box is bash mode even when the
// glyph has scrolled away, and a labelled rule in a narrow pane may carry
// fewer dashes than an unlabelled one.

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/protocol"
)

// repeatedLine has more non-space runes (41) than one typed write carries
// (32), so a window of it never also ends a text one write shorter.
const repeatedLine = "the same line again and again, and then once more."

func TestAPartlyDrawnWriteOfRepeatedTextIsNotVerifiedByAScrolledWindow(t *testing.T) {
	// REGRESSION: with repeated text, a scrolled window that had drawn only part of the last write still ended like the whole text, so it verified and Enter was pressed on incomplete text.
	xs := strings.Repeat("x", 384) // 3 rows of 118 before the last write; it scrolls only on the last one
	lines := strings.TrimSuffix(strings.Repeat(repeatedLine+"\n", 12), "\n")
	for _, c := range []struct {
		name    string
		text    string
		enter   bool
		drawCut int           // runes of the last write never drawn
		drawsAt time.Duration // the last write is drawn this long after it arrives
		ok      bool
	}{
		{"half of the last write of x drawn", xs, true, 16, 0, false},
		// The cost: a window periodic across its width with a period no longer
		// than the unproven write never verifies, even when every rune is drawn.
		{"every x drawn", xs, true, 0, 0, false},
		{"ordinary text", overflowText(12), false, 0, 0, true},
		{"a slow reader of repeated lines", lines, false, 0, 600 * time.Millisecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := evidencedWrites(typedWrites(c.text))
			last := string(ws[len(ws)-1])
			d := overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}
			p := d.draw("")
			m, s, log := claudeMux(t, p)
			var mu sync.Mutex
			var fullAt time.Time
			redraw := func(int) {
				got := strings.TrimSuffix(log.String(), "\r")
				if got == c.text {
					mu.Lock()
					if fullAt.IsZero() {
						fullAt = time.Now()
					}
					since := time.Since(fullAt)
					mu.Unlock()
					switch {
					case since < c.drawsAt:
						got = strings.TrimSuffix(got, last)
					case c.drawCut > 0:
						got = got[:len(got)-c.drawCut]
					}
				}
				setScreen(p, d.draw(got))
			}
			s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

			o := runSend(t, m, sendRequest{mode: sendTyped, text: c.text, enter: c.enter, readyTimeoutMs: 2000})

			if c.ok {
				if o.err != nil || o.rep.verified != verifiedScrolledTail {
					t.Fatalf("send: %v (verified %q), want ok verified scrolled_tail", o.err, o.rep.verified)
				}
				return
			}
			if strings.Contains(log.settle(), "\r") {
				t.Errorf("Enter was pressed (verified %q)", o.rep.verified)
			}
			if o.err == nil {
				t.Fatalf("send ok (verified %q, accept %q), want a refusal", o.rep.verified, o.rep.accept)
			}
			if !strings.Contains(o.err.Error(), "repeats") {
				t.Errorf("error %q does not say the window repeats", o.err)
			}
		})
	}
}

func TestADroppedTextWriteBeforePrintableKeysIsNotVerifiedByAScrolledWindow(t *testing.T) {
	// REGRESSION: a readiness read between printable keys counted as proof that the text before them was drawn, so with repeated text a dropped last text write verified and Enter was pressed.
	text := strings.Repeat("ab", 192) // 3 rows of 118 without the last write
	keys := []string{"a", "b", "a", "b"}
	ws := evidencedWrites(typedWrites(text))
	last := string(ws[len(ws)-1])
	d := overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}
	p := d.draw("")
	m, s, log := claudeMux(t, p)
	redraw := func(int) {
		got := strings.TrimSuffix(log.String(), "\r")
		if strings.HasPrefix(got, text) {
			got = strings.TrimSuffix(text, last) + got[len(text):] // the last text write is never drawn
		}
		setScreen(p, d.draw(got))
	}
	s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

	o := runSend(t, m, sendRequest{mode: sendTyped, text: text, keys: keys, enter: true, readyTimeoutMs: 2000})

	if strings.Contains(log.settle(), "\r") {
		t.Errorf("Enter was pressed (verified %q)", o.rep.verified)
	}
	if o.err == nil {
		t.Fatalf("send ok (verified %q, accept %q), but a text write was never drawn", o.rep.verified, o.rep.accept)
	}
}

func TestAScrolledWindowThatAlsoEndsAShorterTextIsAmbiguous(t *testing.T) {
	// REGRESSION: a scrolled window was judged only by ending the text, so a window that equally ended the text without its latest write verified.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(p)
	full := overflowText(30)
	window := overflowWindow(28, 30)
	for _, c := range []struct {
		name, exact, proven string
		ok                  bool
	}{
		{"ordinary text, nothing proven", full, "", true},
		{"ordinary text, all but the last item proven", full, overflowText(29), true},
		// The window repeated: it ends the text and the text one window shorter.
		{"a repeated window, nothing proven", full + "\n" + window, "", false},
		// A reader that had drawn only the first copy shows the same window.
		{"a repeated window, the first copy proven", full + "\n" + window, full, false},
		{"a repeated window, all but its last item proven", full + "\n" + window, full + "\n" + overflowWindow(28, 29), true},
	} {
		chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: c.exact, Pre: plainPre(t), ProvenBefore: c.proven})
		if got := chk.Verdict == BoxVerified; got != c.ok {
			t.Errorf("%s: %v %q (%s), want verified=%v", c.name, chk.Verdict, chk.Verified, chk.Detail, c.ok)
		}
		if !c.ok && !chk.WindowAmbiguous {
			t.Errorf("%s: WindowAmbiguous false, want true so the settle wait waits", c.name)
		}
	}
}

func TestAScrolledVerifyIsNotConfirmedByAHistoryEntryOfAPrefix(t *testing.T) {
	// REGRESSION: after a scrolled verify a `❯` entry holding only a long prefix of the prompt matched the baseline, so a truncated submit could be confirmed.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(p)
	full := overflowText(30)
	chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: full, Pre: plainPre(t)})
	if chk.Verdict != BoxVerified || chk.Verified != verifiedScrolledTail {
		t.Fatalf("CheckBox: %v %q (%s), want verified scrolled_tail", chk.Verdict, chk.Verified, chk.Detail)
	}
	entry := func(text string) promptEntry {
		return promptEntry{Text: text, Key: inputKey(text), RenderedKey: renderedKey(text)}
	}
	if matches(entry(overflowText(29)), chk.Baseline) {
		t.Errorf("an entry of the prompt without its last item matched")
	}
	if !matches(entry(full), chk.Baseline) {
		t.Errorf("an entry of the whole prompt did not match")
	}
}

func TestAReplacementDraftWithTheSameVisibleEndIsNotStillInTheBox(t *testing.T) {
	// REGRESSION: after a scrolled verify and an Enter, a different draft whose window ended the same way read as the text still in the box, and the guarded Enter was pressed again on it.
	text := overflowText(12)
	d := overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}
	p := d.draw("")
	m, s, log := claudeMux(t, p)
	redraw := func(int) {
		got := log.String()
		if strings.Contains(got, "\r") {
			got = "A different draft, one line longer than the prompt.\n" + text
		}
		setScreen(p, d.draw(got))
	}
	s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

	o := runSend(t, m, sendRequest{mode: sendTyped, text: text, enter: true, readyTimeoutMs: 5000})

	if n := strings.Count(log.settle(), "\r"); n != 1 {
		t.Errorf("Enter pressed %d times, want once: the box holds another draft", n)
	}
	if o.err == nil {
		t.Fatalf("send ok (accept %q) with no evidence", o.rep.accept)
	}

	// The same at the verdict: the window's rows alone are not the state.
	full := overflowText(30)
	q := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(q)
	chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: full, Pre: plainPre(t)})
	if chk.Verdict != BoxVerified {
		t.Fatalf("CheckBox: %v (%s), want verified", chk.Verdict, chk.Detail)
	}
	sc := parseClaudeView(g.screenView())
	sc.BoxAbove++
	if v := acceptVerdict(sc, chk.Baseline, nil); v.State == AcceptInBox {
		t.Errorf("a box with one more row hidden above read as the text still in the box")
	}
}

func TestABashSendThatOverflowsFromAnOrdinaryBoxIsVerifiedAndConfirmed(t *testing.T) {
	// REGRESSION: a `!` typed into an empty ordinary box switches it to bash mode, but a scrolled verify kept the ordinary mode, so the `! cmd` history entry never confirmed the send.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(p)
	full := overflowText(30)
	chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: "!" + full, Pre: plainPre(t)})
	if chk.Verdict != BoxVerified || chk.Verified != verifiedScrolledTail {
		t.Fatalf("CheckBox: %v %q (%s), want verified scrolled_tail", chk.Verdict, chk.Verified, chk.Detail)
	}
	shell := promptEntry{Text: full, Key: inputKey(full), RenderedKey: renderedKey(full), Shell: true}
	if !matches(shell, chk.Baseline) {
		t.Errorf("the `! cmd` entry of the whole command did not match")
	}
	plain := shell
	plain.Shell = false
	if matches(plain, chk.Baseline) {
		t.Errorf("a `❯` entry matched a bash-mode send")
	}
}

func TestALabelledRuleWithFewDashesIsABoxRuleInANarrowPane(t *testing.T) {
	// REGRESSION: in a narrow pane a `↑ N more` label leaves fewer than twenty dashes, so the rule was not a box rule and readiness said no_input_box.
	for _, cols := range []int{30, 24} {
		for _, n := range []string{"10", "100"} {
			up := "─── ↑ " + n + " more "
			rule := strings.Repeat("─", cols)
			rows := textRows([]string{
				" ▐▛███▛█   Claude Code v2.1.329",
				"",
				up + strings.Repeat("─", cols-len([]rune(up))),
				"  item nine",
				"  item ten",
				rule,
				"  ⏵⏵ auto mode on",
			})
			sc := parseClaudeScreen(rows, cols)
			if !sc.BoxVisible || sc.BoxAbove == 0 {
				t.Errorf("%d columns, ↑ %s more: BoxVisible=%v BoxAbove=%d, want the scrolled box", cols, n, sc.BoxVisible, sc.BoxAbove)
			}
		}
	}
	// A labelled row that does not fill the pane is no rule.
	rows := textRows([]string{"", "─── ↑ 10 more ───", "  item", strings.Repeat("─", 30), "  ⏵⏵ auto mode on"})
	if sc := parseClaudeScreen(rows, 30); sc.BoxVisible {
		t.Errorf("a short labelled row was taken for a box rule")
	}
}

func TestAScrolledPasteTokenVerifyOffersTheWholeText(t *testing.T) {
	// REGRESSION: a scrolled box verified by its paste token offered the visible window as the acceptance key, so only an entry of the window would confirm the send.
	cols := 100
	label := "─── ↑ 4 more "
	lines := append(append([]string(nil), claudeBanner...),
		"",
		label+strings.Repeat("─", cols-len([]rune(label))),
		"  the end of what was typed before the paste",
		"  [Pasted text #2 +40 lines]",
		strings.Repeat("─", cols),
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	)
	p := newScrollPane(len(lines), cols)
	feed(p, "\x1b[H\x1b[2J"+strings.Join(lines, "\r\n"))
	g, _ := gatedClaudeOn(p)
	body := "the start of a long prompt\nthe end of what was typed before the paste\n" + strings.Repeat("a pasted line\n", 40)
	for _, c := range []struct {
		name, exact, sent string
		shell             bool
	}{
		{"plain", body, body, false},
		{"bash", "!" + body, body, true},
	} {
		chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: c.exact, Pasted: true, PasteAbove: 1, Pre: plainPre(t)})
		if chk.Verdict != BoxVerified || chk.Verified != verifiedPasteToken {
			t.Fatalf("%s: CheckBox %v %q (%s), want verified paste_token", c.name, chk.Verdict, chk.Verified, chk.Detail)
		}
		if chk.Baseline.VerifiedKey != inputKey(c.sent) || chk.Baseline.SentKey != inputKey(c.sent) {
			t.Errorf("%s: VerifiedKey %q SentKey %q, want the whole text's key", c.name, chk.Baseline.VerifiedKey, chk.Baseline.SentKey)
		}
		if cd := chk.Baseline.controllerData.(claudeBaseline); cd.shell != c.shell {
			t.Errorf("%s: baseline shell=%v, want %v", c.name, cd.shell, c.shell)
		}
	}
}

func TestADroppedTextWriteIsNeverHiddenByTheKeysAfterIt(t *testing.T) {
	// REGRESSION: printable keys typed after a dropped text write moved a scrolled window to an end no shorter text shares, so the send verified and Enter was pressed with the text write missing.
	for _, c := range []struct {
		name string
		text string
		drop bool
	}{
		{"the last text write dropped", strings.Repeat("x", 384), true},
		{"nothing dropped", overflowText(12), false}, // the control
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := evidencedWrites(typedWrites(c.text))
			last := string(ws[len(ws)-1])
			d := overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}
			p := d.draw("")
			m, s, log := claudeMux(t, p)
			redraw := func(int) {
				got := strings.TrimSuffix(log.String(), "\r")
				if c.drop && strings.HasPrefix(got, c.text) {
					got = strings.TrimSuffix(c.text, last) + got[len(c.text):]
				}
				setScreen(p, d.draw(got))
			}
			s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

			o := runSend(t, m, sendRequest{mode: sendTyped, text: c.text, keys: []string{"x", "x", "x", "Z"}, enter: c.drop, readyTimeoutMs: 2000})

			if !c.drop {
				if o.err != nil || o.rep.verified != verifiedScrolledTail {
					t.Fatalf("send: %v (verified %q), want ok verified scrolled_tail", o.err, o.rep.verified)
				}
				return
			}
			got := log.settle()
			if strings.Contains(got, "\r") {
				t.Errorf("Enter was pressed (verified %q) with a text write never drawn", o.rep.verified)
			}
			if o.err == nil {
				t.Fatalf("send ok (verified %q, accept %q), but a text write was never drawn", o.rep.verified, o.rep.accept)
			}
			if strings.Contains(got, "Z") {
				t.Errorf("the keys were typed after a text write the box never showed")
			}
		})
	}
}

func TestNoEnterIsResentAfterAScrolledVerify(t *testing.T) {
	// REGRESSION: after a scrolled verify, a box still showing the same window got a second Enter, though a different draft with the same hidden count and visible rows looks exactly the same.
	for _, c := range []struct {
		name    string
		d       overflowDrawer
		enters  int
		unknown bool // answered unconfirmed rather than still_in_box
	}{
		{"scrolled", overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}, 1, true},
		{"not scrolled", overflowDrawer{rows: 40, cols: 120, capped: true, capRows: 30}, 2, false}, // the control: the retry stays
	} {
		t.Run(c.name, func(t *testing.T) {
			text := overflowText(12)
			p := c.d.draw("")
			m, s, log := claudeMux(t, p)
			redraw := func(int) { setScreen(p, c.d.draw(strings.ReplaceAll(log.String(), "\r", ""))) }
			s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

			o := runSend(t, m, sendRequest{mode: sendTyped, text: text, enter: true, readyTimeoutMs: 5000})

			if n := strings.Count(log.settle(), "\r"); n != c.enters {
				t.Errorf("Enter pressed %d times, want %d", n, c.enters)
			}
			if o.err == nil {
				t.Fatalf("send ok (accept %q) with no evidence", o.rep.accept)
			}
			if got := protocol.ReasonOf(o.err) == protocol.ReasonUnconfirmed; got != c.unknown {
				t.Errorf("reason %q (%v), want unconfirmed=%v", protocol.ReasonOf(o.err), o.err, c.unknown)
			}
		})
	}
}
