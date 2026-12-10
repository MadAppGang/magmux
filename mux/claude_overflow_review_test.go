package mux

// The edges of a scrolled input box that a window onto the text cannot show
// by itself: hidden rows make a blank window non-empty, a window that did not
// move is no evidence for the write that should have moved it, the tail alone
// is no evidence for the whole prompt, a hidden `!` glyph still means bash
// mode, and the scrollback re-read must neither mask a dialog nor clip, nor
// copy more history than the box needs.

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/protocol"
)

// plainPre is a pre-typing baseline taken on an ordinary (not bash-mode)
// empty box: what a gated send carries into its verify.
func plainPre(t *testing.T) AcceptBaseline {
	t.Helper()
	sc := claudeScreenAt(t, "s11-overflow-fullscreen", "idle")
	if !sc.BoxVisible || sc.BoxShell {
		t.Fatalf("s11 idle: BoxVisible=%v BoxShell=%v, want an ordinary empty box", sc.BoxVisible, sc.BoxShell)
	}
	return newAcceptBaseline(sc, "x", "x", 0, time.Now(), 0)
}

// shellPre is a pre-typing baseline taken on an empty box in bash mode.
func shellPre(t *testing.T) AcceptBaseline {
	t.Helper()
	sc := claudeScreenAt(t, "s7-bashmode", "bash-mode-empty")
	if !sc.BoxVisible || !sc.BoxShell {
		t.Fatalf("s7 bash-mode-empty: BoxVisible=%v BoxShell=%v, want a bash-mode box", sc.BoxVisible, sc.BoxShell)
	}
	return newAcceptBaseline(sc, "x", "x", 0, time.Now(), 0)
}

// blankWindowBox is a fullscreen box scrolled past its top whose visible
// window is three blank rows: the text above ends in blank lines.
func blankWindowBox(cols int) []styledRow {
	rule := strings.Repeat("─", cols)
	label := "─── ↑ 5 more "
	return textRows([]string{
		" ▐▛███▛█   Claude Code v2.1.329",
		"",
		label + strings.Repeat("─", cols-len([]rune(label))),
		"",
		"",
		"",
		rule,
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	})
}

func TestABlankWindowOverHiddenRowsIsNotAnEmptyBox(t *testing.T) {
	// REGRESSION: a scrolled box whose visible rows were blank read as an empty box, so a send could type into hidden text and submit it.
	sc := parseClaudeScreen(blankWindowBox(100), 100)
	if !sc.BoxVisible || sc.BoxAbove != 5 {
		t.Fatalf("BoxVisible=%v BoxAbove=%d, want the scrolled box", sc.BoxVisible, sc.BoxAbove)
	}
	old := time.Now().Add(-time.Minute)
	r := decideReadiness(readinessInput{
		now: time.Now(), tt: ttyState{Raw: true, ChangedAt: old, FirstRawAt: old, SawReset: true, SampledAt: time.Now()},
		sc: sc, everReady: true, boxSince: old, bracketPaste: true, q: ReadinessQuery{Class: ClassType, Types: true},
	})
	if r.Ready || r.Reason != protocol.ReasonBoxNotEmpty || !r.BoxHasText {
		t.Errorf("readiness %+v, want box_not_empty with BoxHasText: rows are hidden above the window", r)
	}
	for _, exact := range []string{"", "hello"} {
		v, _, _, detail := judgeBox(sc, BoxExpect{Class: ClassType, TypedText: true, Exact: exact, Pre: plainPre(t)})
		if v == BoxEmpty {
			t.Errorf("Exact %q: judged empty (%s); a box with hidden rows is never empty", exact, detail)
		}
		if exact != "" && (v != BoxMismatch || !strings.Contains(detail, "hidden")) {
			t.Errorf("Exact %q: %v %q, want a mismatch naming the hidden rows", exact, v, detail)
		}
	}
}

func TestATypedSendWhoseLastChunkNeverDrawsIsNotVerifiedByAnUnchangedWindow(t *testing.T) {
	// REGRESSION: with repeated lines, a scrolled window that stayed as it was before the last write still ended like the text, so a dropped chunk verified.
	text := strings.TrimSuffix(strings.Repeat(repeatedLine+"\n", 12), "\n")
	ws := evidencedWrites(typedWrites(text))
	last := string(ws[len(ws)-1])
	for _, c := range []struct {
		name    string
		drawsAt time.Duration // the last write is drawn this long after it arrives; < 0: never
		ok      bool
	}{
		{"slow reader", 600 * time.Millisecond, true},
		{"dropped last chunk", -1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := overflowDrawer{rows: 16, cols: 120, capped: true, capRows: 3}
			p := d.draw("")
			m, s, log := claudeMux(t, p)
			var mu sync.Mutex
			var fullAt time.Time
			redraw := func(int) {
				got := log.String()
				if got == text {
					mu.Lock()
					if fullAt.IsZero() {
						fullAt = time.Now()
					}
					since := time.Since(fullAt)
					mu.Unlock()
					if c.drawsAt < 0 || since < c.drawsAt {
						got = strings.TrimSuffix(got, last)
					}
				}
				setScreen(p, d.draw(got))
			}
			s.beforeReady, s.beforeCheck, s.beforeAccept = redraw, redraw, redraw

			o := runSend(t, m, sendRequest{mode: sendTyped, text: text, readyTimeoutMs: 5000})

			if c.ok {
				if o.err != nil || o.rep.verified != verifiedScrolledTail {
					t.Fatalf("send: %v (verified %q), want ok verified scrolled_tail once the last chunk is drawn", o.err, o.rep.verified)
				}
				return
			}
			if o.err == nil {
				t.Fatalf("send ok (verified %q, accept %q), but the last chunk was never drawn", o.rep.verified, o.rep.accept)
			}
			if got := log.settle(); strings.Contains(got, "\r") {
				t.Errorf("Enter was pressed")
			}
		})
	}
}

func TestAScrolledVerifyOffersTheWholeTextAsEvidenceNotTheWindow(t *testing.T) {
	// REGRESSION: after a scrolled verify the acceptance baseline held only the window's key, so a record of just the visible tail counted as the whole prompt submitted.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(p)
	full := overflowText(30)
	chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: full, Pre: plainPre(t)})
	if chk.Verdict != BoxVerified || chk.Verified != verifiedScrolledTail {
		t.Fatalf("CheckBox: %v %q (%s), want verified scrolled_tail", chk.Verdict, chk.Verified, chk.Detail)
	}
	if chk.Baseline.VerifiedKey != inputKey(full) {
		t.Errorf("VerifiedKey is %d bytes, want the whole text's key (%d bytes)", len(chk.Baseline.VerifiedKey), len(inputKey(full)))
	}
	sc := parseClaudeView(g.screenView())
	if v := acceptVerdict(sc, chk.Baseline, nil); v.State != AcceptInBox {
		t.Errorf("the box still shows the verified window: %v, want in_box", v.State)
	}
	after := chk.Baseline.At.Add(time.Second)
	tail := []promptMark{{key: inputKey(overflowWindow(28, 30)), seq: chk.Baseline.controllerData.(claudeBaseline).transcriptSeq + 1, submitted: after}}
	if v := acceptVerdict(sc, chk.Baseline, tail); v.State == AcceptTaken {
		t.Errorf("a transcript record of only the visible tail was taken as evidence")
	}
	whole := []promptMark{{key: inputKey(full), seq: tail[0].seq, submitted: after}}
	if v := acceptVerdict(sc, chk.Baseline, whole); v.State != AcceptTaken {
		t.Errorf("a transcript record of the whole text: %v, want taken", v.State)
	}
}

func TestAScrolledBoxInBashModeIsNotVerifiedForAPlainSend(t *testing.T) {
	// REGRESSION: a box that was in bash mode before typing could overflow and hide its `!` glyph, and the plain text then verified and would run as a shell command.
	p := claudePaneAt(t, "s11-overflow-fullscreen", "overflow-end")
	g, _ := gatedClaudeOn(p)
	full := overflowText(30)
	for _, c := range []struct {
		name  string
		exact string
		pre   AcceptBaseline
		ok    bool
	}{
		{"plain send into an ordinary box", full, plainPre(t), true},
		{"plain send into a bash-mode box", full, shellPre(t), false},
		{"bash send into a bash-mode box", "!" + full, shellPre(t), true},
		{"no pre-typing baseline", full, AcceptBaseline{}, false},
	} {
		chk := g.CheckBox(BoxExpect{Class: ClassSubmit, TypedText: true, Exact: c.exact, Pre: c.pre})
		if got := chk.Verdict == BoxVerified; got != c.ok {
			t.Errorf("%s: %v %q (%s), want verified=%v", c.name, chk.Verdict, chk.Verified, chk.Detail, c.ok)
		}
	}
}

func TestABoxWithRowsHiddenBelowIsNeverVerifiedByAnySend(t *testing.T) {
	// REGRESSION: a send whose content is unknowable verified a `↓ N more` box as non_empty, so Enter could submit a box whose cursor was not at its end.
	sc := claudeScreenAt(t, "s11-overflow-fullscreen", "cursor-up")
	if v, verified, _, _ := judgeBox(sc, BoxExpect{Class: ClassSubmit}); v == BoxVerified {
		t.Errorf("Exact unset: verified %q, want a mismatch", verified)
	}
}

func TestTheScrollbackReReadNeverMasksADialog(t *testing.T) {
	// REGRESSION: the scrollback re-read could join a stale prompt in history to a dialog's rule and report a box where a dialog was showing.
	for _, c := range []struct{ scenario, label, dialog string }{
		{"s2-permission", "dialog-permission", "permission"},
		{"s2-permission", "dialog-question", "question"},
		{"s5-insert-plan", "dialog-plan", "plan"},
	} {
		p := claudePaneAt(t, c.scenario, c.label)
		g, _ := gatedClaudeOn(p)
		sc := parseClaudeView(g.screenView())
		if sc.BoxVisible || sc.Dialog != c.dialog {
			t.Errorf("%s/%s: BoxVisible=%v Dialog=%q, want the %s dialog", c.scenario, c.label, sc.BoxVisible, sc.Dialog, c.dialog)
		}
	}

	// A stale box's top rule and prompt in history, and below them a
	// continuation row over the real permission dialog of s2.
	rule := strings.Repeat("─", 100)
	dashed := strings.Repeat("╌", 100)
	lines := []string{
		rule,
		"❯ an old prompt that scrolled away",
		"  and its continuation row",
		rule,
		" Bash command",
		` Tip: auto mode handles these prompts for you — choose "switch to auto mode" below`,
		" Create empty file zz-cap-perm.txt",
		dashed,
		" touch zz-cap-perm.txt",
		dashed,
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and always allow access to",
		"      /private/tmp/scratchpad",
		"      from this project",
		"   3. Yes, and switch to auto mode · auto mode handles these prompts for you",
		"   4. No",
		"",
		" Esc to cancel · Tab to amend",
	}
	p := newScrollPane(len(lines)-2, 100)
	feed(p, strings.Join(lines, "\r\n"))
	if sc := parseClaudeView(p.tailView(0)); sc.Dialog != "permission" {
		t.Fatalf("the viewport alone: Dialog=%q, want permission (the test's screen is wrong)", sc.Dialog)
	}
	g, _ := gatedClaudeOn(p)
	if sc := parseClaudeView(g.screenView()); sc.BoxVisible || sc.Dialog != "permission" {
		t.Errorf("stale history: BoxVisible=%v (%q) Dialog=%q, want the permission dialog and no box", sc.BoxVisible, sc.BoxText, sc.Dialog)
	}
}

func TestTheScrollbackReReadKeepsRowsWiderThanThePane(t *testing.T) {
	// REGRESSION: a history row printed before the pane narrowed was cut to the new width, so the inline box read from it lost text.
	p := newScrollPane(4, 40)
	var lines []string
	for i := 0; i < 8; i++ {
		lines = append(lines, strings.Repeat(string(rune('a'+i)), 39)+"|")
	}
	feed(p, strings.Join(lines, "\r\n"))
	p.resize(0, 0, 4, 20)
	v := p.tailViewHistory(3)
	if v.Live != 3 {
		t.Fatalf("Live = %d, want 3", v.Live)
	}
	for i := 0; i < v.Live; i++ {
		if got := len([]rune(v.Rows[i].Text)); got != 40 {
			t.Errorf("history row %d is %d runes (%q), want the 40 it was printed with", i, got, v.Rows[i].Text)
		}
	}
}

func TestALabelledRuleIsABoxRuleInANarrowPane(t *testing.T) {
	// REGRESSION: in a narrow pane the `↑ N more` label split the rule's run of dashes below the rule threshold, and the box was not found.
	for _, cols := range []int{40, 30} {
		up := "─── ↑ 3 more "
		down := "─── ↓ 2 more "
		rows := textRows([]string{
			" ▐▛███▛█   Claude Code v2.1.329",
			"",
			up + strings.Repeat("─", cols-len([]rune(up))),
			"  item one",
			"  item two",
			down + strings.Repeat("─", cols-len([]rune(down))),
			"  ⏵⏵ auto mode on",
		})
		sc := parseClaudeScreen(rows, cols)
		if !sc.BoxVisible || sc.BoxAbove != 3 || sc.BoxBelow != 2 {
			t.Errorf("%d columns: BoxVisible=%v BoxAbove=%d BoxBelow=%d, want the box with 3 above and 2 below",
				cols, sc.BoxVisible, sc.BoxAbove, sc.BoxBelow)
		}
	}
}

func TestTheScrollbackReReadStopsAtTheBoxTop(t *testing.T) {
	// The re-read copies only the history the box needs: it stops at the box's top rule instead of reading the whole bound.
	p := claudePaneAt(t, "s12-overflow-inline", "overflow-end")
	g, _ := gatedClaudeOn(p)
	v := g.screenView()
	if v.Live == 0 || len(v.Rows) < 2 {
		t.Fatalf("no history read: Live %d", v.Live)
	}
	if !isBoxRule(v.Rows[0], v.Cols) {
		t.Errorf("first row read %q, want the box's top rule", v.Rows[0].Text)
	}
	if _, _, ok := promptRowStart(v.Rows[1]); !ok {
		t.Errorf("second row read %q, want the box's prompt row", v.Rows[1].Text)
	}
}
