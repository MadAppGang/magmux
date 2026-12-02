package mux

// The final verify against a reader that never catches up on the last write:
// the box stays behind past the deadline.

import (
	"strings"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/protocol"
)

// TestAReaderStillBehindAtTheDeadlineIsAMismatch: the box holds the first two
// writes and never the third. The verify waits for it to the deadline, then
// answers text_mismatch with the text typed once and no Enter, and the detail
// says the box held the start of the text.
func TestAReaderStillBehindAtTheDeadlineIsAMismatch(t *testing.T) {
	text := strings.Repeat("abcdefghij", 7) // three typed writes: 32 + 32 + 6
	if n := len(evidencedWrites(typedWrites(text))); n != 3 {
		t.Fatalf("evidencedWrites(70 runes) = %d writes, the test assumes 3", n)
	}
	var rd *lastStallReader
	g := &fakeGate{checkFn: func(want BoxExpect, _ int) BoxCheck { return rd.check(want) }}
	m, _, log := gatedMux(t, g)
	rd = newLastStallReader(t, log, text, time.Hour)

	const readyMs = 2000
	req := sendRequest{mode: sendTyped, text: text, enter: true, readyTimeoutMs: readyMs}
	o := runSend(t, m, req)

	wantErr(t, o, protocol.CodeNotAccepted, protocol.ReasonTextMismatch, true)
	if o.err == nil {
		return
	}
	for _, w := range []string{
		"does not hold what was typed",
		"held the start of the text",
		"had not drawn the rest by the deadline",
		"nothing was retyped",
	} {
		if !strings.Contains(o.err.Error(), w) {
			t.Errorf("error %q does not contain %q", o.err, w)
		}
	}
	if empty, stated := protocol.BoxEmptyOf(o.err); !stated || empty {
		t.Errorf("boxEmpty = %v (stated %v), want false, stated: the box held text", empty, stated)
	}
	if got := log.settle(); got != text {
		t.Errorf("the child received %q; want the text once and no Enter", got)
	}
	if o.elapsed < readyMs*time.Millisecond {
		t.Errorf("the send gave up after %v, before the %dms deadline", o.elapsed, readyMs)
	}
	if b := sendBudget(req); o.elapsed > b {
		t.Errorf("the send took %v, past its budget %v", o.elapsed, b)
	}
	noRetype(t, o)
}

// TestABehindBoxAfterATerminalResetIsNotWaitedFor: the box holds the first two
// writes and never the third, and the termios changed after the first byte.
// resumeTyping stops on a terminal reset, and the final verify matches it: the
// box is not waited for to the deadline but settles as a mismatch, and the
// detail names the reset rather than a reader still catching up.
func TestABehindBoxAfterATerminalResetIsNotWaitedFor(t *testing.T) {
	text := strings.Repeat("abcdefghij", 7) // three typed writes: 32 + 32 + 6
	if n := len(evidencedWrites(typedWrites(text))); n != 3 {
		t.Fatalf("evidencedWrites(70 runes) = %d writes, the test assumes 3", n)
	}
	var (
		rd  *lastStallReader
		log *byteLog
	)
	g := &fakeGate{checkFn: func(want BoxExpect, _ int) BoxCheck {
		chk := rd.check(want)
		// The reset is reported only once every write has reached the child,
		// so typing runs to its end and only the final verify sees it.
		chk.TermiosChanged = strings.HasPrefix(log.String(), text)
		return chk
	}}
	m, _, l := gatedMux(t, g)
	log = l
	rd = newLastStallReader(t, log, text, time.Hour)

	const readyMs = 10000
	req := sendRequest{mode: sendTyped, text: text, enter: true, readyTimeoutMs: readyMs}
	o := runSend(t, m, req)

	wantErr(t, o, protocol.CodeNotAccepted, protocol.ReasonTextMismatch, true)
	if o.err == nil {
		return
	}
	msg := o.err.Error()
	for _, w := range []string{
		"does not hold what was typed",
		"the terminal reset its stdin after the text was typed",
		"the rest was not waited for",
	} {
		if !strings.Contains(msg, w) {
			t.Errorf("error %q does not contain %q", msg, w)
		}
	}
	if strings.Contains(msg, "had not drawn the rest by the deadline") {
		t.Errorf("error %q names a reader still behind at the deadline; the reset is the reason", msg)
	}
	if ty, _ := protocol.TypingOf(o.err); ty.Stopped != "" {
		t.Errorf("typingStopped = %q; every write was made before the reset", ty.Stopped)
	}
	if empty, stated := protocol.BoxEmptyOf(o.err); !stated || empty {
		t.Errorf("boxEmpty = %v (stated %v), want false, stated: the box held text", empty, stated)
	}
	if got := log.settle(); got != text {
		t.Errorf("the child received %q; want the text once and no Enter", got)
	}
	if limit := verifySettle + 2*time.Second; o.elapsed > limit {
		t.Errorf("the send took %v; a behind box after a reset settles at about %v, well under the %dms deadline", o.elapsed, verifySettle, readyMs)
	}
	noRetype(t, o)
}
