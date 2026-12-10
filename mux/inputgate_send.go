package mux

// ── the gated send (architecture §3) ─────────────────────────────────────────
//
// A `send` to a gated pane does not type until the tool can receive it, does
// not press Enter until the box holds exactly what it typed, and does not
// answer ok until a USER PROMPT carrying that content appears. Every other
// send — an ungated pane, a KEYS send, `noGate` — never reaches this code and
// is today's, byte for byte (R6).
//
// The rules that keep it honest, in the order deliverGated meets them:
//
//   - Deadlines are VALUES, never contexts [E]. gateDeadline is computed when
//     the delivery starts and is read by the loops; the ctx a delivery pauses
//     on is the lane item's or an ExecContext, which only Quiesce cancels, so a
//     caller giving up never truncates a delivery half-typed.
//   - No lock is held across a wait. paneByID takes and drops treeMu; p.mu is
//     taken only inside injectPTY, tailView and liveness; the gate's own
//     methods take their own leaf locks.
//   - Every write is preceded by a SYNCHRONOUS readiness decision [D]: the
//     post-token InputReadiness before the first byte, the between-writes
//     check before every later one, CheckBox before the Enter and before a
//     re-sent Enter.
//   - Enter never reaches a dialog, an unverified box or a non-final
//     position [B]; dismissal presses Escape and nothing else (R5).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MadAppGang/magmux/protocol"
)

// Gate timing. The acceptance window is protocol's, because a client's
// default wait (protocol.SendBudget) counts it.
const (
	gateStep = 50 * time.Millisecond
	// typedVerifyStep paces the box reads of a typed send waiting for the
	// box to show the chunks written so far; protocol's, because SendBudget
	// counts it.
	typedVerifyStep = protocol.SendTypedVerifyStep
	typedChunkMin   = protocol.SendTypedChunkMin
	dismissMax      = 3 // per send, gate and pre-Enter together
	dismissGap      = 400 * time.Millisecond
	acceptWindow    = protocol.SendAcceptWindow // per window; at most three
	acceptStep      = 50 * time.Millisecond

	// The pre-Enter verify's settle wait (settleBox); protocol's, because
	// SendBudget counts them.
	verifyStep   = protocol.SendVerifyStep
	verifySettle = protocol.SendVerifySettle
	verifyMax    = protocol.SendVerifyMax
	verifyMin    = protocol.SendVerifyMin
)

// accept values (the reply's `accept`).
const (
	acceptConfirmed = "confirmed"
	acceptResent    = "resent_enter"
	acceptInBox     = "in_box"
	// acceptSubmittedByOther: the text left the box through ANOTHER writer's
	// Enter (a human keystroke, a noGate send, a remote `input` op), and
	// evidence attributable to this text appeared. magmux pressed no Enter, so
	// the reply's `enter` is false.
	acceptSubmittedByOther = "submitted_by_other"
)

// sendClassification is admit's verdict on a send.
type sendClassification struct {
	g     InputGate
	gated bool
	class SendClass
	keys  []string // after normalisation: a trailing Enter key moved onto enter
	enter bool
	text  string // after normalisation: on a gated pane every CR / CRLF is "\n"
}

// gatedText is the text a gated send delivers, or why it cannot be delivered.
//
// A CR in the text is a NEWLINE, and becomes "\n" (CRLF too). Written raw it
// would be a keystroke Return in the middle of the instruction: an unverified
// submit of everything before it, after which the box check sees only the
// rest and the reply says nothing was submitted (review H1). Normalised, a
// multi-line auto text takes the bracketed path (query().Paste, rule i), typed
// mode is unchanged (typedWrites already maps every spelling to one ctrl-j),
// and inside a bracketed paste a CR was a newline already. So normalising is
// the meaning the caller wrote, in every mode, and refusing would only turn
// CRLF text from Windows clients into errors.
//
// Every OTHER control rune but tab is refused: ctrl-c interrupts, Escape
// dismisses a dialog or ends a bracketed paste early, DEL and ctrl-u edit the
// box. None of them is text the box check could account for, and a send that
// half-ran cannot be verified.
func gatedText(idx int, text string) (string, error) {
	for i, r := range text {
		if r == '\r' || r == '\n' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return "", sockErrf(sockCodeBadRequest,
				"pane %d is gated: the text holds control character %U at byte %d; nothing was sent (send keys for it, or noGate)", idx, r, i)
		}
	}
	if !strings.Contains(text, "\r") {
		return text, nil
	}
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), nil
}

// isEnterKey reports whether a key submits: anything whose bytes are Return,
// so `enter`, `return` and a literal "\r" alike.
func isEnterKey(k string) bool {
	b, ok := keyBytes(k)
	return ok && string(b) == "\r"
}

// printableKey reports whether a key types exactly one printable rune into
// the box (`a`, `2`, `space`); every other key is an editing key.
func printableKey(k string) (rune, bool) {
	b, ok := keyBytes(k)
	if !ok {
		return 0, false
	}
	r, size := utf8.DecodeRune(b)
	if size != len(b) || r == utf8.RuneError || !unicode.IsPrint(r) {
		return 0, false
	}
	return r, true
}

// classifySend applies the Enter-position rule and classifies the send (§3.2).
// On a pane that is not gated, or with noGate, it changes nothing.
//
//	KEYS    no text, no paste, no submit (any keys, printable or not): ungated
//	TYPE    text or paste, no submit                                  : gated
//	SUBMIT  a final Enter — enter:true, or a trailing enter key       : gated
//
// Printable keys alone never make a TYPE (r3 H1): `{"keys":["2"],"enter":false}`
// answers a numbered dialog deliberately, ungated.
func classifySend(p *Pane, r sendRequest) (sendClassification, error) {
	out := sendClassification{keys: r.keys, enter: r.enter, text: r.text}
	g := inputGateOf(p)
	if g == nil || r.noGate {
		return out, nil
	}
	text, err := gatedText(r.idx, r.text)
	if err != nil {
		return out, err
	}
	n := len(r.keys)
	for i, k := range r.keys {
		if _, ok := keyBytes(k); !ok {
			return out, sockErrf(sockCodeBadRequest,
				"pane %d is gated: unknown key %q; nothing was sent (a send that half-ran could not be verified)", r.idx, k)
		}
		if isEnterKey(k) && i != n-1 {
			return out, sockErrf(sockCodeBadRequest,
				"on a gated pane Enter may only be the final key of a send; split the request (key %d of %d is %q)", i+1, n, k)
		}
	}
	trailing := n > 0 && isEnterKey(r.keys[n-1])
	if trailing && r.enter {
		return out, sockErrf(sockCodeBadRequest,
			`on a gated pane a send presses Enter once: the last key is %q and "enter" is true; set "enter":false or drop the key`, r.keys[n-1])
	}
	keys, submit := r.keys, r.enter
	if trailing {
		keys, submit = keys[:n-1:n-1], true
	}
	cls := ClassKeys
	switch {
	case submit:
		cls = ClassSubmit
	case r.text != "" || r.mode == sendPaste:
		cls = ClassType
	}
	if cls == ClassKeys {
		return out, nil
	}
	if r.mode == sendTyped {
		// One write past the paste threshold is taken as a paste, and a blank
		// run must go in one write with the visible rune after it.
		for _, w := range evidencedWrites(typedWrites(text)) {
			if n := max(utf8.RuneCount(w), len(w)); n > pasteCollapseRunes {
				return out, sockErrf(sockCodeBadRequest,
					"pane %d is gated: typed text holds a run of %d blank runes that must go in one write with the text after it, %d long, past the %d-rune paste threshold; nothing was sent (send it as paste or auto)",
					r.idx, utf8.RuneCount(w)-utf8.RuneCountInString(strings.TrimLeftFunc(string(w), unicode.IsSpace)), n, pasteCollapseRunes)
			}
		}
	}
	return sendClassification{g: g, gated: true, class: cls, keys: keys, enter: submit, text: text}, nil
}

// sendReport is what a gated delivery observed, for the reply and the ack.
// Gated is false for every other send, and then nothing here is meaningful.
type sendReport struct {
	Gated       bool
	keys        int  // keys as delivered (a trailing Enter key became the submit)
	enter       bool // a submit
	waited      time.Duration
	dismissed   []string
	verified    string
	accept      string
	evidence    string
	resentEnter bool
	lastEsc     time.Time
	// writes counts the text chunks and keys that reached the PTY, of
	// writesTotal the delivery would make (the Enter and any Escape are not
	// counted). stopped says why typing ended before the last of them
	// (protocol.TypingStopped*), and is "" when it did not.
	writes, writesTotal int
	stopped             string
}

// typing is how far the typing got, as the wire states it; nil when nothing
// was written, so a send that typed nothing states no typing keys.
func (r sendReport) typing() *protocol.Typing {
	if r.writes == 0 {
		return nil
	}
	t := protocol.Typing{Writes: r.writes, WritesTotal: r.writesTotal}
	if r.writes < r.writesTotal {
		t.Stopped = r.stopped
	}
	return &t
}

// typingStopped reports whether typing ended before the last write.
func (r sendReport) typingStopped() bool { return r.stopped != "" && r.writes < r.writesTotal }

// stopClause names a typing stop in a reply's words.
func (r sendReport) stopClause() string {
	return fmt.Sprintf("typing stopped after %d of %d writes (%s)", r.writes, r.writesTotal, r.stopped)
}

// addTo puts the gated reply keys on a send's result (§5.4). An ungated
// report adds nothing, so an ungated reply is byte-identical to today's.
func (r sendReport) addTo(result map[string]any) {
	if !r.Gated || result == nil {
		return
	}
	result["keys"] = r.keys
	result["enter"] = r.enter
	result["waitedMs"] = r.waited.Milliseconds()
	if len(r.dismissed) > 0 {
		result["dismissed"] = r.dismissed
	}
	if r.verified != "" {
		result["verified"] = r.verified
	}
	if r.accept != "" {
		result["accept"] = r.accept
	}
	if r.evidence != "" {
		result["evidence"] = r.evidence
	}
	// An ok reply has made every write, so it never carries typingStopped.
	if t := r.typing(); t != nil {
		result["writes"] = t.Writes
		result["writesTotal"] = t.WritesTotal
	}
}

// gatedAckText is the ⇦ continuation for a gated send:
//
//	waited 2.4s · dismissed dialog:permission · 118 bytes + enter · verified exact · accepted (history)
func gatedAckText(bytes int, r sendReport, err error) string {
	parts := []string{fmt.Sprintf("waited %.1fs", r.waited.Seconds())}
	for _, k := range r.dismissed {
		parts = append(parts, "dismissed "+protocol.ReasonDialogPrefix+k)
	}
	parts = append(parts, deliveryParts(bytes, r.keys, r.enter))
	if r.typingStopped() {
		parts = append(parts, fmt.Sprintf("typing stopped %d/%d (%s)", r.writes, r.writesTotal, r.stopped))
	}
	if r.verified != "" {
		parts = append(parts, "verified "+strings.ReplaceAll(r.verified, "_", " "))
	}
	if err != nil {
		parts = append(parts, gatedOutcome(err))
		return strings.Join(parts, " · ")
	}
	switch r.accept {
	case acceptConfirmed:
		parts = append(parts, "accepted ("+r.evidence+")")
	case acceptResent:
		parts = append(parts, "accepted after re-sent Enter ("+r.evidence+")")
	case acceptInBox:
		parts = append(parts, "in box, not submitted")
	case acceptSubmittedByOther:
		parts = append(parts, "submitted by another writer, not by magmux ("+r.evidence+")")
	}
	return strings.Join(parts, " · ")
}

// gatedOutcome names a failed gated send in the panel's words (§4.4), then
// the error itself.
func gatedOutcome(err error) string {
	head := ""
	switch protocol.ReasonOf(err) {
	case protocol.ReasonTextMismatch:
		head = "not submitted: text mismatch"
	case protocol.ReasonEmptyBox:
		head = "not submitted: box empty"
	case protocol.ReasonStillInBox:
		head = "not accepted: still in box"
	case protocol.ReasonUnconfirmed:
		head = "not accepted: unconfirmed"
	default:
		if verbErrCode(err) == protocol.CodeBusy {
			head = "refused: busy (" + protocol.ReasonOf(err) + ")"
		}
	}
	if head == "" {
		return err.Error()
	}
	return head + ": " + err.Error()
}

// gateErr is a gate error with its reason and typed flag.
func gateErr(code, reason string, typed bool, format string, a ...any) *protocol.Error {
	e := protocol.Errr(code, reason, format, a...)
	e.Typed = typed
	return e
}

// maybeSubmitted marks a not_accepted whose text may already be in the
// conversation through another writer's Enter: the one reply a caller must
// never answer by sending again, so it carries a flag rather than only words.
func maybeSubmitted(e *protocol.Error) *protocol.Error {
	e.MaybeSubmitted = true
	return e
}

// boxBehind reports whether box (a CheckBox's Box, the controller's inputKey
// of the box) holds only the START of written — less than all of it — while
// still holding held, what the box held at the first byte (expectBox, or
// nothing): the reader has not taken the rest yet. A box that lost what it
// held is not behind, it changed. A bash-mode box shows the text without the
// `!` that switched into it, so both spellings are tried.
func boxBehind(box, written, held string) bool {
	if !keyStartsWith(box, inputKey(held)) {
		return false
	}
	for _, w := range []string{written, strings.TrimPrefix(written, "!")} {
		if keyStartsWith(inputKey(w), box) && inputKey(w) != box {
			return true
		}
	}
	return false
}

// behindOf is the ONE "the reader is behind" test of a box check: the window
// form for a scrolled box, boxBehind for every other.
func behindOf(chk BoxCheck, written, held string) bool {
	if chk.Scrolled {
		// A window that has not moved since the latest write has not drawn
		// it yet, whatever it shows; one that ends the text equally without
		// part of that write may not have drawn all of it.
		return chk.WindowUnchanged || chk.WindowAmbiguous || boxBehindWindow(chk.Box, written)
	}
	return boxBehind(chk.Box, written, held)
}

// boxBehindWindow is boxBehind for a box scrolled past its top
// (BoxCheck.Scrolled): box is the key of the visible WINDOW, which is not a
// prefix of the text. The reader is behind when that window is non-empty and
// occurs inside the written key but not at its end: it has not drawn the
// last write yet. What the box held at the first byte is hidden above the
// window and cannot be checked. Behind only ever waits; it never verifies.
func boxBehindWindow(box, written string) bool {
	if box == "" {
		return false
	}
	for _, w := range []string{written, strings.TrimPrefix(written, "!")} {
		k := inputKey(w)
		if !strings.Contains(k, "\x00") && strings.Contains(k, box) && !strings.HasSuffix(k, box) {
			return true
		}
	}
	return false
}

// keyStartsWith reports whether the inputKey k begins with the inputKey p. A
// key over inputKeyMax is its bounded prefix, NUL, and its rune count; such a
// p is a prefix of k only when k is over the bound too, their bounded parts
// agree and p counts fewer runes.
func keyStartsWith(k, p string) bool {
	kb, kn, kOver := strings.Cut(k, "\x00")
	pb, pn, pOver := strings.Cut(p, "\x00")
	switch {
	case !pOver:
		return strings.HasPrefix(kb, pb)
	case !kOver:
		return false
	}
	ki, _ := strconv.Atoi(kn)
	pi, _ := strconv.Atoi(pn)
	return kb == pb && pi < ki
}

// withBoxEmpty states on a text_mismatch whether the final verify read the
// box EMPTY after this send typed, so a caller can branch on it without
// parsing the detail. Any other error is returned unchanged.
func withBoxEmpty(e *protocol.Error, empty bool) *protocol.Error {
	if e.Code == protocol.CodeNotAccepted && e.Reason == protocol.ReasonTextMismatch {
		e.BoxEmpty = &empty
	}
	return e
}

// typingToken is the pane's cap-1 typing token (D12). Lazily created; never
// removed (Magmux.typingTokens).
func (m *Magmux) typingToken(p *Pane) chan struct{} {
	if v, ok := m.typingTokens.Load(p); ok {
		return v.(chan struct{})
	}
	v, _ := m.typingTokens.LoadOrStore(p, make(chan struct{}, 1))
	return v.(chan struct{})
}

// acceptWindower lets a TEST gate shorten the acceptance windows; a real
// controller does not implement it and gets acceptWindow.
type acceptWindower interface{ acceptWindowFor() time.Duration }

func (d *sendDelivery) acceptWindow() time.Duration {
	if w, ok := d.g.(acceptWindower); ok {
		if v := w.acceptWindowFor(); v > 0 {
			return v
		}
	}
	return acceptWindow
}

// query is what this delivery will do to the box (ReadinessQuery).
//
// Paste is true for a paste and for an AUTO text holding a newline: that is
// the text pasteWrap brackets, and on a gated pane it waits for Claude to
// enable bracketed paste (rule i) — unbracketed, its first newline would land
// as a keystroke in the middle of the prompt.
func (d *sendDelivery) query() ReadinessQuery {
	types := d.text != "" || d.mode == sendPaste
	for _, k := range d.keys {
		if _, ok := printableKey(k); ok {
			types = true
		}
	}
	baseline := d.knowableContent()
	if baseline != "" {
		baseline = d.expectBox + baseline
	}
	return ReadinessQuery{
		Class:     d.class,
		Types:     types,
		Paste:     d.mode == sendPaste || (d.mode == sendAuto && strings.Contains(d.text, "\n")),
		Baseline:  baseline,
		ExpectBox: d.expectBox,
	}
}

// knowableContent is what this delivery will put into an EMPTY box when
// every key is printable: the text plus the keys' runes — the Exact the box
// check will expect. "" when an editing key makes it unknowable.
func (d *sendDelivery) knowableContent() string {
	var b strings.Builder
	b.WriteString(d.text)
	for _, k := range d.keys {
		r, ok := printableKey(k)
		if !ok {
			return ""
		}
		b.WriteRune(r)
	}
	return b.String()
}

// liveness is the per-iteration check every gate loop makes: the pane still
// exists and its child can still be written to.
func (d *sendDelivery) liveness(typed bool) *protocol.Error {
	p := d.m.paneByID(d.idx)
	if p == nil {
		return gateErr(protocol.CodeNoSuchPane, "", typed, "no pane %d (it was closed during the send)", d.idx)
	}
	p.mu.Lock()
	gone := p.dead || p.ptmx == nil
	p.mu.Unlock()
	if gone {
		return gateErr(protocol.CodePaneDead, "", typed, "pane %d: its child exited during the send", d.idx)
	}
	return nil
}

// tryDismiss presses Escape on a dismissable dialog when the request asked for
// it (R5): only Escape, only when the controller says Escape DECLINES what is
// showing, at most dismissMax per send and dismissGap apart. It reports
// whether it pressed.
//
// The Escape is a write, so the caller holds the pane's typing token: the
// step-6 loop already does, and the gate presses only after acquiring it
// (dismissDue), so an Escape can never land between another delivery's
// chunks (review M5b).
func (d *sendDelivery) tryDismiss(r InputReadiness, rep *sendReport) (bool, *protocol.Error) {
	if !d.dismissDue(r, rep) {
		return false, nil
	}
	if !d.p.injectPTY([]byte{0x1b}) {
		return false, gateErr(protocol.CodePaneDead, "", false,
			"pane %d rejected the Escape: its child has exited or its PTY is closed", d.idx)
	}
	rep.lastEsc = time.Now()
	rep.dismissed = append(rep.dismissed, strings.TrimPrefix(r.Reason, protocol.ReasonDialogPrefix))
	return true, nil
}

// dismissDue reports whether tryDismiss would press Escape on r now: asked
// for, dismissable, under the per-send count and past the gap.
func (d *sendDelivery) dismissDue(r InputReadiness, rep *sendReport) bool {
	if !d.dismiss || !r.Dismissable || len(rep.dismissed) >= dismissMax {
		return false
	}
	return rep.lastEsc.IsZero() || time.Since(rep.lastEsc) >= dismissGap
}

// notReadyErr is the gate's refusal: nothing was typed.
func (d *sendDelivery) notReadyErr(r InputReadiness, start time.Time) *protocol.Error {
	return gateErr(protocol.CodeBusy, r.Reason, false,
		"pane %d: claude-code is not ready for input (%s: %s) after %s; nothing was typed",
		d.idx, r.Reason, r.Detail, time.Since(start).Round(10*time.Millisecond))
}

// waitReady is step 1, the gate: ask until ready, or until a dismissal is due,
// until deadline. It writes NOTHING: a due Escape is pressed by the caller
// after it holds the typing token (review M5b).
func (d *sendDelivery) waitReady(ctx context.Context, q ReadinessQuery, start, deadline time.Time, rep *sendReport) error {
	for {
		if err := d.liveness(false); err != nil {
			return err
		}
		r := d.g.InputReadiness(q)
		if r.Ready || d.dismissDue(r, rep) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return d.notReadyErr(r, start)
		}
		if !pause(ctx, gateStep) {
			return d.cancelled("nothing")
		}
	}
}

// acquireToken is step 2's wait for the typing token, bounded by the same
// deadline and by Quiesce. Tried once without blocking first, so a passed
// deadline never loses a coin toss to a free token.
func (d *sendDelivery) acquireToken(ctx context.Context, tok chan struct{}, start, deadline time.Time) error {
	select {
	case tok <- struct{}{}:
		return nil
	default:
	}
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case tok <- struct{}{}:
		return nil
	case <-ctx.Done():
		return d.cancelled("nothing")
	case <-t.C:
		return gateErr(protocol.CodeBusy, protocol.ReasonTypingInProgress, false,
			"pane %d: another delivery is typing into the pane, still after %s; nothing was typed",
			d.idx, time.Since(start).Round(10*time.Millisecond))
	}
}

// deliverGated is the gated delivery, steps 1–9 of §3.3.
func (d *sendDelivery) deliverGated(ctx context.Context, done func(sendReport, error)) {
	var chunks [][]byte // the typed text's writes, for a typed send
	textWrites := 0
	switch {
	case d.mode == sendTyped:
		chunks = evidencedWrites(typedWrites(d.text))
		textWrites = len(chunks)
	case d.mode == sendPaste, d.text != "":
		textWrites = 1 // the paste markers are written even around no text
	}
	rep := &sendReport{Gated: true, keys: len(d.keys), enter: d.enter, writesTotal: textWrites + len(d.keys)}
	start := time.Now()
	deadline := start.Add(d.readyWait)
	tok := d.m.typingToken(d.p)
	held := false
	gateWaited := time.Duration(-1) // the gate and the token
	var waitedPre time.Duration     // the pre-Enter re-wait
	var waitedType time.Duration    // resuming typing between writes

	// Step 9, on every path: release the token, record the ack, answer. An
	// error of a send that wrote states how far the typing got: ONE site, so
	// no gated error path can miss it.
	finish := func(err error) {
		if held {
			<-tok
			held = false
		}
		if gateWaited < 0 {
			gateWaited = time.Since(start)
		}
		rep.waited = gateWaited + waitedPre + waitedType
		if rep.writes >= rep.writesTotal {
			rep.stopped = ""
		}
		var pe *protocol.Error
		if err != nil && errors.As(err, &pe) {
			pe.Typing = rep.typing()
		}
		d.m.control.recordAck(d.seq, err == nil, verbErrCode(err), ackText(d.text, d.keys, d.enter, rep, err))
		if done != nil {
			done(*rep, err)
		}
	}
	fail := func(err *protocol.Error) { finish(err) }
	if ctx.Err() != nil {
		finish(d.cancelled("nothing"))
		return
	}

	// Steps 1 and 2: the gate, the token, then the post-token re-ask — the
	// AUTHORITY for the first byte [D]. Between it and the first injectPTY
	// there is only NotifyInput, an atomic flip: no pause, no I/O, no lock wait.
	q := d.query()
	// gate runs steps 1 and 2 until the post-token re-ask is ready, and
	// returns holding the token. It is entered again through regate.
	gate := func() (InputReadiness, error) {
		for {
			if err := d.waitReady(ctx, q, start, deadline, rep); err != nil {
				return InputReadiness{}, err
			}
			if err := d.acquireToken(ctx, tok, start, deadline); err != nil {
				return InputReadiness{}, err
			}
			held = true
			r := d.g.InputReadiness(q)
			if r.Ready {
				return r, nil
			}
			// Not ready: a due Escape is pressed now, with the token held,
			// and the token is released before waiting for the box to come
			// back.
			if _, err := d.tryDismiss(r, rep); err != nil {
				return InputReadiness{}, err
			}
			<-tok
			held = false
			if !time.Now().Before(deadline) {
				return InputReadiness{}, d.notReadyErr(r, start)
			}
			if !pause(ctx, gateStep) {
				return InputReadiness{}, d.cancelled("nothing")
			}
		}
	}
	// regate is the gate entered again, token released, to the SAME
	// deadline: when the first byte's own re-ask (the keys loop) finds the
	// pane not ready. Its time is the gate's, so
	// waitedMs counts it (r3 LOW).
	regate := func() (InputReadiness, error) {
		if held {
			<-tok
			held = false
		}
		t0 := time.Now()
		r, err := gate()
		gateWaited += time.Since(t0)
		return r, err
	}
	r, err := gate()
	if err != nil {
		finish(err)
		return
	}
	gateWaited = time.Since(start)

	// Step 3: the turn starts at the FIRST byte of the delivery, and only
	// then (D9, r3 M1). announce runs inside write and before the Enter —
	// after the last readiness check that authorised that byte — so a send
	// that writes nothing (busy at the first key's re-ask, cancelled) never
	// announces a turn.
	announced := false
	announce := func() {
		if !announced {
			announced = true
			notifyInput(d.p)
		}
	}

	// Step 4: typing, once. Before every write after the first, a
	// screen-and-termios check: a dialog stops the typing (busy, typed);
	// anything else not ready is waited out by resumeTyping, which lets the
	// next write go only once the box holds exactly what was written. wrote
	// is the typed flag.
	wrote := false
	// authWindow is the box's on-screen state at the last ready read that
	// authorised a write (the first byte's re-ask, between(), or
	// resumeTyping's verified read), and lastWin that state as it stood
	// before the latest write that added a visible rune ("" after a write of
	// none): a box scrolled past its top still in that state has not drawn
	// the write, so it cannot verify it (BoxExpect.WindowBefore).
	authWindow, lastWin := r.Window, ""
	// proven is what a VERIFIED box check last showed the box to hold (the
	// gate proved it held prefix): a readiness answer never advances it, so
	// a write no box check has seen drawn stays unproven to the final verify
	// (BoxExpect.ProvenBefore).
	proven := d.expectBox
	dialogErr := func(reason string) *protocol.Error {
		return gateErr(protocol.CodeBusy, reason, true,
			"pane %d: a %s dialog appeared while the text was being typed, after %d of %d writes; typing stopped and Enter was not pressed",
			d.idx, strings.TrimPrefix(reason, protocol.ReasonDialogPrefix), rep.writes, rep.writesTotal)
	}
	between := func() (notReady bool, err *protocol.Error) {
		if !wrote {
			return false, nil
		}
		c := d.g.InputReadiness(ReadinessQuery{Class: ClassSubmit})
		if c.Ready {
			authWindow = c.Window
			return false, nil
		}
		if strings.HasPrefix(c.Reason, protocol.ReasonDialogPrefix) {
			rep.stopped = protocol.TypingStoppedDialog
			return true, dialogErr(c.Reason)
		}
		return true, nil
	}
	// typedAt is the delivery's first byte.
	var typedAt time.Time
	write := func(b []byte, what string) *protocol.Error {
		announce()
		if !wrote {
			typedAt = time.Now()
		}
		if !d.p.injectPTY(b) {
			rep.stopped = protocol.TypingStoppedPaneDead
			return gateErr(protocol.CodePaneDead, "", wrote,
				"pane %d rejected the %s: its child has exited or its PTY is closed", d.idx, what)
		}
		wrote = true
		rep.writes++
		if inputKey(string(b)) != "" {
			lastWin = authWindow
		} else {
			lastWin = ""
		}
		return nil
	}
	cancelledTyped := func(before string) error {
		err := d.cancelled(before)
		if e, ok := err.(*protocol.Error); ok {
			e.Typed = wrote
		}
		if rep.stopped == "" {
			rep.stopped = protocol.TypingStoppedCancelled
		}
		return err
	}

	// boxKnown: the box held nothing, or (expectBox) exactly what the gate
	// required, when the first byte went in; prefix is that content.
	knownOf := func(rr InputReadiness) bool { return !rr.BoxHasText || (d.expectBox != "" && q.Types) }
	prefix := d.expectBox
	boxKnown, pasteAbove := knownOf(r), r.MaxPaste
	pre := r.Pre // the pre-typing acceptance baseline, from the read that authorised the first byte
	typedText, pasted, stopped := false, false, false

	// resumeTyping waits, between two writes, for the box to hold exactly
	// what was written. A typed send runs it before every chunk after the
	// first; the keys loop runs it after a not-ready answer. The typing token
	// stays HELD: releasing it would let another delivery type into a box
	// that holds half of this one. It does not go back through the gate
	// either, whose first-byte query would refuse this send's own
	// half-written text as a box that is not empty.
	//
	// Every step reads the box with one CheckBox — a synchronous termios
	// sample and a fresh screen, the authority for the next byte [D] —
	// expecting exactly what was written. It returns "" the moment the box
	// holds it, and the caller writes the next chunk at once. A box that holds
	// only the start of what was written (empty included) is a reader that
	// has not caught up yet, and is waited for to the deadline. Otherwise it
	// returns why typing stopped for good: a termios change since the first
	// byte (the reader may have reset, and typing on could join copies), a box
	// holding something else unchanged for the settle interval, the send's
	// own deadline, or content that is not knowable, so there is nothing to
	// wait for. A non-nil error answers the send: a dialog, a dead pane, or
	// Quiesce. Nothing is retyped and nothing is cleared, ever.
	resumeTyping := func(written string, knowable bool, step, floor time.Duration) (string, error) {
		if !knowable {
			return protocol.TypingStoppedNotReady, nil
		}
		want := BoxExpect{Class: d.class, Exact: written, TypedText: true, Pasted: pasted, PasteAbove: pasteAbove, TypedAt: typedAt, Pre: pre, WindowBefore: lastWin, ProvenBefore: proven}
		// A prefix with no visible rune (blanks, or the lone `!` that switched
		// to bash mode) is held by a box that reads empty: judgeBox would
		// call it empty, not a mismatch.
		invisible := inputKey(strings.TrimPrefix(written, "!")) == ""
		t0 := time.Now()
		defer func() { waitedType += time.Since(t0) }()
		// The send's deadline, lifted to this wait's own floor: a reader that
		// draws each chunk slowly still gets the measured render lag for
		// every chunk, however much of the deadline the earlier ones spent.
		dl := deadline
		if floor > 0 && t0.Add(floor).After(dl) {
			dl = t0.Add(floor)
		}
		var (
			last       BoxCheck
			have       bool // last is the previous read, and it was ready
			stableFrom time.Time
		)
		for {
			if err := d.liveness(true); err != nil {
				return protocol.TypingStoppedPaneDead, err
			}
			chk := d.g.CheckBox(want)
			now := time.Now()
			if chk.TermiosChanged {
				return protocol.TypingStoppedTerminalReset, nil
			}
			switch cr := chk.Readiness; {
			case !cr.Ready && strings.HasPrefix(cr.Reason, protocol.ReasonDialogPrefix):
				return protocol.TypingStoppedDialog, dialogErr(cr.Reason)
			case !cr.Ready:
				have = false // not the box: the stability clock restarts
			case chk.Verdict == BoxVerified, invisible && chk.Verdict == BoxEmpty:
				authWindow = chk.Window // this read authorises the next write
				proven = written
				return "", nil
			case behindOf(chk, written, prefix):
				// The reader has not taken the rest yet: wait, to the
				// deadline. Nothing else is written meanwhile.
				have = false
			default:
				// The box may still be drawing after the blink, so a
				// mismatch is concluded only once it has held unchanged for
				// the settle interval.
				if !have || !sameBox(last, chk) {
					last, have, stableFrom = chk, true, now
				}
				if now.Sub(stableFrom) >= verifySettle {
					return protocol.TypingStoppedBoxChanged, nil
				}
			}
			if !now.Before(dl) {
				return protocol.TypingStoppedDeadline, nil
			}
			if !pause(ctx, step) {
				return protocol.TypingStoppedCancelled, cancelledTyped("rest of the text")
			}
		}
	}
	// waitedFor files resumeTyping's answer: why typing stopped, and the
	// error that answers the send. answered: the send has been answered.
	// stop: typing stopped for good.
	waitedFor := func(why string, rerr error) (stop, answered bool) {
		if why != "" {
			rep.stopped = why
		}
		if rerr != nil {
			finish(rerr)
			return true, true
		}
		return why != "", false
	}
	// keepTyping runs between() and, on a not-ready answer, resumeTyping.
	// written is called only on a not-ready answer, so the prefix is built
	// only when there is something to wait for.
	keepTyping := func(written func() string, knowable bool) (stop, answered bool) {
		notReady, err := between()
		if err != nil {
			fail(err)
			return true, true
		}
		if !notReady {
			return false, false
		}
		return waitedFor(resumeTyping(written(), knowable, gateStep, 0))
	}
	// typedNext authorises a typed send's next chunk. The evidence is the box
	// holding exactly what was written so far, never a readiness answer alone
	// and never a pause: a reader that takes its input late still shows the
	// earlier box, in raw mode, with nothing changing, so readiness says
	// ready while nothing is being read. A box whose content is not knowable
	// (it was not empty at the first byte) can only be asked for readiness,
	// at the ungated pace.
	typedNext := func(written string) (stop, answered bool) {
		if !wrote {
			return false, false
		}
		if !boxKnown {
			if !pause(ctx, typedChunkGap) {
				finish(cancelledTyped("rest of the typed text"))
				return true, true
			}
			return keepTyping(func() string { return written }, false)
		}
		if ctx.Err() != nil {
			finish(cancelledTyped("rest of the typed text"))
			return true, true
		}
		return waitedFor(resumeTyping(written, true, typedVerifyStep, typedChunkMin))
	}

	switch d.mode {
	case sendTyped:
		var typedSoFar strings.Builder
		for _, w := range chunks {
			stop, answered := typedNext(prefix + typedSoFar.String())
			if answered {
				return
			}
			if stop {
				stopped = true
				break
			}
			if err := write(w, "text"); err != nil {
				fail(err)
				return
			}
			typedSoFar.Write(w)
			typedText = true
		}
	case sendPaste:
		// Written even when empty: the markers alone are the gesture.
		if err := write([]byte("\x1b[200~"+d.text+"\x1b[201~"), "text"); err != nil {
			fail(err)
			return
		}
		typedText, pasted = d.text != "", true
	default:
		if d.text != "" {
			b, bracketed := d.p.pasteWrapped(d.text)
			if err := write(b, "text"); err != nil {
				fail(err)
				return
			}
			typedText = true
			pasted = bracketed || utf8.RuneCountInString(d.text) > pasteCollapseRunes || len(d.text) > pasteCollapseRunes
		}
	}
	var exactKeys []rune
	allPrintable := true
	// What the keys loop has put in the box so far, while it is knowable:
	// the text, unless it collapsed into a paste token, plus every key
	// written, while each was printable.
	keysWritten, editedBox := []rune(nil), false
	for _, k := range d.keys {
		kr, printable := printableKey(k)
		if printable {
			exactKeys = append(exactKeys, kr)
		} else {
			allPrintable = false
		}
		if stopped {
			continue
		}
		if !pause(ctx, keyGap) {
			finish(cancelledTyped("key " + k))
			return
		}
		if !wrote {
			// The delivery's FIRST byte is this key, and the readiness that
			// authorised it is a keyGap old now: a reset or a dialog in
			// that pause would be missed (review H4). Re-ask with the
			// gate's own query; not ready sends the delivery back to the
			// gate, nothing written.
			rr := d.g.InputReadiness(q)
			if !rr.Ready {
				if rr, err = regate(); err != nil {
					finish(err)
					return
				}
			}
			boxKnown, pasteAbove, pre, authWindow = knownOf(rr), rr.MaxPaste, rr.Pre, rr.Window
		}
		var stop, answered bool
		if d.mode == sendTyped && typedText && len(keysWritten) == 0 && !editedBox && boxKnown {
			// The first key after typed text waits for the box to hold the
			// WHOLE text, the evidence the typed loop takes between writes.
			// A readiness answer is no such proof: keys typed after a text
			// write the box never drew can move a scrolled window to an end
			// that matches the text plus the keys.
			stop, answered = typedNext(prefix + d.text)
		} else {
			stop, answered = keepTyping(func() string { return prefix + d.text + string(keysWritten) }, boxKnown && !pasted && !editedBox)
		}
		if answered {
			return
		}
		if stop {
			stopped = true
			continue
		}
		b, _ := keyBytes(k)
		if err := write(b, "key "+k); err != nil {
			fail(err)
			return
		}
		if printable {
			typedText = true
			keysWritten = append(keysWritten, kr)
		} else {
			editedBox = true
		}
	}

	// Step 5: let the TUI draw the last write.
	if !pause(ctx, pilotSendDelay) {
		finish(cancelledTyped("box check"))
		return
	}

	// Step 6: the box check — a bounded settle wait (settleBox), to the
	// SAME deadline, run at least once.
	expect := BoxExpect{Class: d.class, TypedText: typedText, Pasted: pasted, PasteAbove: pasteAbove, TypedAt: typedAt, Pre: pre, WindowBefore: lastWin, ProvenBefore: proven}
	if boxKnown && allPrintable && (d.text != "" || len(exactKeys) > 0) {
		// The box was empty when the first byte went in and nothing edited
		// it, so its content is knowable. Pastes included: Claude shows them
		// expanded in history, so the SENT key is what confirms them (phase 3).
		expect.Exact = prefix + d.text + string(exactKeys)
	}
	// held is what the box held at the first byte. A send whose typing
	// stopped never wrote the rest, so a box behind it is not a reader
	// catching up and is not waited for.
	settle, ok := d.settleBox(ctx, expect, prefix, !stopped, deadline, wrote, rep, &waitedPre, fail, func() {
		finish(cancelledTyped("enter"))
	})
	if !ok {
		return
	}
	chk := settle.chk

	// An empty box after typing knowable content: before anything else,
	// ask whether the text was SUBMITTED. A human keystroke, a noGate
	// send or a remote `input` op takes no typing token, so somebody
	// else's Enter can have submitted it while it sat in the box (r3
	// review M2). Evidence against the pre-typing baseline — a new user
	// entry or a fresh transcript record for this text — is the answer:
	// the text was taken, so the send is ok. The reply says WHO submitted
	// it (r4 M3): accept:"submitted_by_other", and `enter` false, because
	// magmux pressed no Enter — for a TYPE send as much as for a SUBMIT,
	// since the text is no longer in the box.
	// A send whose typing stopped never answers ok: part of its text was
	// never written, so evidence for the whole of it cannot be this send's.
	if chk.Verdict == BoxEmpty && typedText && expect.Exact != "" && !pre.At.IsZero() && !stopped {
		if v := d.g.InputAccepted(pre); v.State == AcceptTaken {
			rep.accept, rep.evidence, rep.enter = acceptSubmittedByOther, v.Evidence, false
			finish(nil)
			return
		}
	}

	// An emptied box is NEVER retyped. An empty box does not prove Claude
	// Code read the text: a Claude Code that drew its box and stopped
	// reading stdin leaves the copy unread in the pty, and anything written
	// after it queues behind it. A ctrl-u is no cancel for unread bytes —
	// Claude Code ignores it inside a read of about 64 bytes or more, and
	// its early-input capture drops every byte below 0x20 but tab, LF and
	// CR while keeping the printable ones — so a clear plus a second copy
	// lands, when it resumes reading, as two joined copies. Nothing seen
	// from outside proves the text was lost: a termios reset does not
	// (libuv's raw mode switch uses TCSADRAIN, which does not flush the
	// input queue), and neither does a box blank for the whole verify
	// window. So the send answers with what it saw, one copy typed, and
	// the caller decides.
	var (
		noLoss     bool   // the box stayed empty with no reset and not for the whole window
		windowCut  bool   // ... and the deadline cut the verify window short
		resetSeen  bool   // the box stayed empty, and the termios changed after the first byte
		neverDrawn bool   // the box stayed empty on every read of the whole verify window
		pasteLost  bool   // a paste's box stayed empty
		leftBox    bool   // the box showed the text, then emptied without our Enter
		convMoved  string // the box stayed empty and THIS changed since the pre-typing baseline
	)
	if chk.Verdict == BoxEmpty && typedText {
		switch {
		case settle.sawText:
			leftBox = true
		case !settle.emptyHeld:
		case expect.Pasted:
			pasteLost = true
		case settle.convChanged != "":
			convMoved = settle.convChanged
		case settle.termiosChanged:
			resetSeen = true
		case settle.neverDrawn:
			neverDrawn = true
		default:
			noLoss, windowCut = true, settle.windowCut
		}
	}
	if chk.Verdict != BoxVerified {
		reason := boxVerdictReason(chk.Verdict, expect)
		// boxEmpty: the final verify read the box empty after this send typed
		// (stayed empty, never drawn, a reset, a lost paste, a conversation
		// change, or text that showed and then left); false when it held text.
		boxEmpty := chk.Verdict == BoxEmpty
		if reason == protocol.ReasonEmptyBox {
			fail(gateErr(protocol.CodeNotAccepted, reason, wrote,
				"pane %d: the input box is empty, so there is nothing to submit; Enter was not pressed", d.idx))
			return
		}
		detail := chk.Detail
		if settle.excess != "" {
			detail = settle.excess
		}
		if detail == "" {
			detail = "it differs from what was sent"
		}
		switch {
		case noLoss && windowCut:
			detail += fmt.Sprintf("; it stayed empty but the terminal showed no stdin reset, and the deadline left less than the %s verify window that tells a silent drop from a slow draw, so the text was not retyped", verifyMax)
		case noLoss:
			detail += fmt.Sprintf("; it stayed empty but the terminal showed no stdin reset, and the box was not seen empty on every read for the whole %s verify window, so the text was not retyped", verifyMax)
		case resetSeen:
			detail += "; it stayed empty, and the terminal reset its stdin after the text was typed, but an empty box does not prove Claude Code read the text, so it was not retyped (a second copy could land behind the first, unread)"
		case neverDrawn:
			detail += fmt.Sprintf("; it stayed empty on every read of the whole %s verify window (never drawn), but an empty box does not prove Claude Code read the text, so it was not retyped (a second copy could land behind the first, unread)", verifyMax)
		case pasteLost:
			detail += "; a paste is never retyped, because a late-drawn paste and its retype would be two tokens and Enter would submit both"
		case convMoved != "":
			detail += fmt.Sprintf("; it stayed empty, but %s since before the text was typed, so another writer may have submitted it, and the text was not retyped", convMoved)
		case settle.behindReset:
			detail += "; the box held the start of the text, and the terminal reset its stdin after the text was typed, so the rest was not waited for, Enter was not pressed and nothing was retyped"
		case settle.behind && chk.WindowAmbiguous:
			detail += "; the window still repeated at the deadline, so Enter was not pressed and nothing was retyped"
		case settle.behind:
			detail += "; the box held the start of the text and Claude Code had not drawn the rest by the deadline, so Enter was not pressed and nothing was retyped"
		}
		if settle.unsettled > 0 {
			detail += fmt.Sprintf("; it was still changing when the verify window closed after %s",
				settle.unsettled.Round(10*time.Millisecond))
		}
		if stopped && (leftBox || convMoved != "") {
			detail += "; " + strings.Replace(rep.stopClause(), "typing stopped", "typing had stopped", 1)
		}
		if leftBox {
			// The text was seen in the box and is gone, and magmux pressed no
			// Enter: another writer may have submitted it with no evidence on
			// screen or in the transcript yet. "Nothing was submitted" would
			// invite a retry into a duplicate (r4 M3c).
			fail(withBoxEmpty(maybeSubmitted(gateErr(protocol.CodeNotAccepted, reason, true,
				"pane %d: the input box showed the text and then emptied without magmux's Enter (%s); it is unknown whether another Enter submitted it, so check the conversation before sending it again; magmux pressed no Enter and did not retype it",
				d.idx, detail)), boxEmpty))
			return
		}
		if convMoved != "" {
			// Never drawn, and something a submit changes did change: the
			// text may be in the conversation already, through an Enter that
			// was not magmux's (r5 M1). Same honesty as leftBox.
			fail(withBoxEmpty(maybeSubmitted(gateErr(protocol.CodeNotAccepted, reason, true,
				"pane %d: the input box stayed empty after typing (%s); it is unknown whether another writer's Enter submitted it, so check the conversation before sending it again; magmux pressed no Enter",
				d.idx, detail)), boxEmpty))
			return
		}
		if stopped {
			fail(withBoxEmpty(gateErr(protocol.CodeNotAccepted, reason, true,
				"pane %d: %s, so the rest of the text was never written; the input box does not hold the whole text (%s); Enter was not pressed and nothing was submitted",
				d.idx, rep.stopClause(), detail), boxEmpty))
			return
		}
		fail(withBoxEmpty(gateErr(protocol.CodeNotAccepted, reason, true,
			"pane %d: the input box does not hold what was typed (%s); Enter was not pressed, nothing was submitted, and the box may hold partial text",
			d.idx, detail), boxEmpty))
		return
	}
	if stopped {
		// The box verifies only because the unwritten rest has no visible
		// rune (a blank or newline tail), or because its content was not
		// knowable. Either way it is not the whole send: no Enter, never
		// in_box.
		fail(withBoxEmpty(gateErr(protocol.CodeNotAccepted, protocol.ReasonTextMismatch, true,
			"pane %d: %s; the box holds what was written, but the rest was never written; Enter was not pressed and nothing was submitted",
			d.idx, rep.stopClause()), false))
		return
	}
	rep.verified = chk.Verified
	if d.class == ClassType {
		rep.accept = acceptInBox
		finish(nil)
		return
	}

	// Step 7: Enter, with the baseline already taken from step 6's read. A
	// submit that typed nothing (Enter on text already in the box) starts
	// its turn here.
	announce()
	if !d.p.injectPTY([]byte("\r")) {
		fail(gateErr(protocol.CodePaneDead, "", true,
			"pane %d rejected the enter: its child has exited or its PTY is closed", d.idx))
		return
	}

	// Step 8: acceptance. After a scrolled verify no Enter is re-sent: a
	// different draft with the same hidden-row count and the same visible
	// rows cannot be told from this send's text, so a second Enter could
	// submit somebody else's draft.
	if err := d.waitAccepted(ctx, expect, chk.Baseline, !chk.Scrolled, rep); err != nil {
		fail(err)
		return
	}
	finish(nil)
}

// boxSettle is what one verify's settle wait concluded.
type boxSettle struct {
	chk BoxCheck // the last ready read: verified, or the mismatch it settled on
	// emptyHeld: the box was COMPLETELY empty, and ready, on every read for
	// the whole settle interval at the end of the wait — the fact every
	// "it stayed empty" detail rests on. Never true on a single read.
	emptyHeld bool
	excess    string // the detail of a read that held MORE than typed
	// termiosChanged: some read in the wait saw the termios change after
	// the first typed byte (BoxCheck.TermiosChanged).
	termiosChanged bool
	// neverDrawn: every read from the first ready read to the end of the
	// WHOLE verify window (verifyMax) was ready and COMPLETELY empty, with no
	// termios change — Claude never drew any of the text. Never true when the
	// deadline cut the window short (windowCut).
	neverDrawn bool
	// windowCut: the wait ended on an empty box with no termios change, and
	// the deadline fell before the full verify window could pass.
	windowCut bool
	// sawText: some ready read showed the box holding something (part of the
	// text, all of it, or more). A box that then empties is reported as one
	// the text LEFT, perhaps through another writer's Enter.
	sawText bool
	// convChanged: what the first ready read to see one reported as
	// BoxCheck.ConvChanged — the conversation changed, or a turn started,
	// since the pre-typing baseline. Sticky: a turn that came and went inside
	// the window was still a submit. The reply then says another writer may
	// have submitted the text.
	convChanged string
	unsettled   time.Duration // >0: the window closed with the box still changing
	// behind: the deadline passed with the box holding the start of the
	// text and not the rest, a reader that had not caught up.
	behind bool
	// behindReset: the last read was behind, but the termios had changed
	// since the first byte, so it was not waited for.
	behindReset bool
}

// sameBox reports whether two ready reads saw the same box.
func sameBox(a, b BoxCheck) bool {
	return a.Verdict == b.Verdict && a.Box == b.Box && a.Detail == b.Detail
}

// settleBox is step 6: the pre-Enter verify as a bounded SETTLE WAIT, not one
// read. Claude can take several hundred milliseconds to draw typed text into
// its box (an Ink frame, worse under load), so a read that finds the box
// empty or short may be reading a frame that has not landed yet (V1). The box
// is read every verifyStep — each a synchronous CheckBox, termios sample and
// fresh screen — until:
//
//	verified (exact, or the paste-token rule)              → Enter may follow
//	the content is unchanged for verifySettle, mismatching → mismatch (settled)
//	verifyMax after the first ready read, or the deadline  → mismatch (unsettled)
//
// A not-ready read (a dialog, a reset) is not the box: it gets the old
// pre-Enter treatment — a due Escape, the deadline — and restarts the
// stability clock, so a box is "empty for the whole settle interval" only
// when every read in it was ready and empty. No lock is held across a pause.
//
// One exception to "settled ends the wait": a box that has been COMPLETELY
// empty on every read since the window opened, with no termios change, for
// typed knowable content, is NOT concluded at the settle interval when the
// whole verify window fits before the deadline. The wait runs on to
// verifyMax: text drawn late (inside the window) verifies as usual, and a box
// still blank at the window's end is neverDrawn, which the reply's detail
// names. A termios change during the extension ends it at the next settled
// read. If the deadline would cut the window
// short, the wait ends at the settle interval as before, windowCut.
//
// The other exception: a box BEHIND (boxBehind) — holding the start of what
// was written, more than held, what it held at the first byte, and less than
// all of it — is a reader that has not taken the last write yet, the box
// resumeTyping waits for between writes. It starts no settle clock and no
// verify window: the wait runs to the deadline (floored at verifyMin), and a
// box still behind there is reported as such (behind). Nothing is written
// while it waits. behindOK is false for a send whose typing stopped: the rest
// was never written, so nothing is on its way. Nor is a box behind once the
// termios has changed since the first byte, as resumeTyping stops on a
// terminal reset: it settles like any mismatch and the reply names the reset
// (behindReset).
//
// fail and cancelled answer the send; ok=false means it has been answered.
func (d *sendDelivery) settleBox(ctx context.Context, expect BoxExpect, held string, behindOK bool, deadline time.Time, typed bool,
	rep *sendReport, waitedPre *time.Duration, fail func(*protocol.Error), cancelled func()) (out boxSettle, ok bool) {
	var (
		first      time.Time // the first ready read: the window's start
		last       BoxCheck
		have       bool // last is the previous read, and it was ready
		stableFrom time.Time
		allEmpty   = true // every read since first was ready and BoxEmpty
	)
	// The verify's OWN minimum window (r4 M2): the readiness deadline never
	// cuts it below verifyMin from here, so a send that became ready in the
	// deadline's last moments, or a caller with a small readyTimeoutMs, still
	// waits out the measured render lag instead of judging one read 150 ms
	// after typing (V1). SendBudget counts it.
	if floor := time.Now().Add(verifyMin); deadline.Before(floor) {
		deadline = floor
	}
	// Only typed knowable content that is never a paste token can be "never
	// drawn": for anything else the fact means nothing, and waiting longer
	// would only delay the answer.
	drawable := expect.TypedText && expect.Exact != "" && !expect.Pasted
	for {
		if err := d.liveness(typed); err != nil {
			fail(err)
			return out, false
		}
		chk := d.g.CheckBox(expect)
		now := time.Now()
		if chk.TermiosChanged {
			out.termiosChanged = true
		}
		if !chk.Readiness.Ready {
			have = false
			if !first.IsZero() {
				allEmpty = false // a read that did not observe the box
			}
			cr := chk.Readiness
			pressed, err := d.tryDismiss(cr, rep)
			if err != nil {
				fail(err)
				return out, false
			}
			if !pressed && !now.Before(deadline) {
				fail(gateErr(protocol.CodeBusy, cr.Reason, typed,
					"pane %d: claude-code was not ready for the Enter (%s: %s) by the deadline; the text was typed and Enter was not pressed",
					d.idx, cr.Reason, cr.Detail))
				return out, false
			}
			t0 := time.Now()
			if !pause(ctx, gateStep) {
				cancelled()
				return out, false
			}
			*waitedPre += time.Since(t0)
			continue
		}
		out.chk = chk
		if chk.Verdict == BoxVerified {
			return out, true
		}
		if chk.Excess && out.excess == "" {
			out.excess = chk.Detail
		}
		if chk.ConvChanged != "" && out.convChanged == "" {
			out.convChanged = chk.ConvChanged
		}
		if first.IsZero() {
			first = now
		}
		if chk.Verdict != BoxEmpty {
			allEmpty, out.sawText = false, true
		}
		// A box that holds the start of what was written, past what it held
		// at the first byte, is a reader that has not caught up: the same
		// box resumeTyping waits for between writes. It starts no settle
		// clock and no window; it is read every verifyStep until it
		// verifies, leaves that state, or the deadline passes. Once the
		// termios has changed since the first byte it is not waited for,
		// as resumeTyping stops on a terminal reset: the box falls through
		// to the settle rules and the reply names the reset (behindReset).
		out.behind = false
		behind := behindOK && drawable && chk.Verdict == BoxMismatch && chk.Box != inputKey(held) && behindOf(chk, expect.Exact, held)
		out.behindReset = behind && out.termiosChanged
		if behind && !out.termiosChanged {
			have = false
			if !now.Before(deadline) {
				out.behind = true
				return out, true
			}
			if !pause(ctx, verifyStep) {
				cancelled()
				return out, false
			}
			continue
		}
		if !have || !sameBox(last, chk) {
			last, have, stableFrom = chk, true, now
		}
		full := first.Add(verifyMax)
		cut := deadline.Before(full) // the deadline falls inside the window
		// blank: so far this is a box Claude never drew, with no reset.
		blank := drawable && allEmpty && !out.termiosChanged
		if blank && !cut && !now.Before(full) {
			out.emptyHeld, out.neverDrawn = true, true
			return out, true
		}
		if now.Sub(stableFrom) >= verifySettle && (!blank || cut) {
			out.emptyHeld = chk.Verdict == BoxEmpty
			out.windowCut = blank && cut
			return out, true
		}
		end := full
		if cut {
			end = deadline
		}
		if !now.Before(end) {
			out.unsettled = now.Sub(first)
			return out, true
		}
		if !pause(ctx, verifyStep) {
			cancelled()
			return out, false
		}
	}
}

// waitAccepted is step 8 (§4.3): up to three windows of evidence. Taken is
// the only ok; an empty box is never evidence.
//
//	window 1  Taken → confirmed · InBox → one guarded Enter → window 2 · None → keep polling
//	window 2  Taken → ok · InBox → resent? still_in_box : guarded Enter → window 3 · None → unconfirmed
//	window 3  Taken → resent_enter · InBox → still_in_box · None → unconfirmed
//
// With resend false (a scrolled verify) InBox is read as None: the box still
// showing the window is no proof it holds this send's text, so no Enter is
// re-sent and, without evidence, the send is unconfirmed.
func (d *sendDelivery) waitAccepted(ctx context.Context, expect BoxExpect, b AcceptBaseline, resend bool, rep *sendReport) *protocol.Error {
	win := d.acceptWindow()
	window, resent := 1, false
	end := time.Now().Add(win)
	for {
		if err := d.liveness(true); err != nil {
			return err
		}
		v := d.g.InputAccepted(b)
		if !resend && v.State == AcceptInBox {
			v.State = AcceptNone
		}
		if v.State == AcceptTaken {
			rep.evidence = v.Evidence
			rep.accept = acceptConfirmed
			if rep.resentEnter {
				rep.accept = acceptResent
			}
			return nil
		}
		if time.Now().Before(end) {
			if !pause(ctx, acceptStep) {
				return gateErr(protocol.CodeNotAccepted, protocol.ReasonUnconfirmed, true,
					"pane %d: magmux is shutting down; delivery outcome unknown (Enter was pressed)", d.idx)
			}
			continue
		}
		switch {
		case v.State == AcceptInBox && !resent:
			resent = true
			if err := d.resendEnter(expect, rep); err != nil {
				return err
			}
		case v.State == AcceptNone && window == 1:
			// No Enter: keep polling one more window.
		case v.State == AcceptInBox:
			times := "once"
			if rep.resentEnter {
				times = "twice"
			}
			return gateErr(protocol.CodeNotAccepted, protocol.ReasonStillInBox, true,
				"pane %d: Enter was pressed %s and the text is still in the input box; it was not submitted — do not retype it", d.idx, times)
		default:
			return gateErr(protocol.CodeNotAccepted, protocol.ReasonUnconfirmed, true,
				"pane %d: Enter was pressed, but no user-prompt entry or transcript entry appeared within %s; the prompt may have been lost or may have been taken without a visible sign",
				d.idx, time.Duration(window)*win)
		}
		window++
		end = time.Now().Add(win)
	}
}

// resendEnter is the guarded re-send: a write, so it gets the pre-Enter
// treatment — one CheckBox, and only a ready, verified box lets the \r go.
// Refused, it sends nothing and the window plays out.
func (d *sendDelivery) resendEnter(expect BoxExpect, rep *sendReport) *protocol.Error {
	c := d.g.CheckBox(expect)
	if !c.Readiness.Ready || c.Verdict != BoxVerified {
		return nil
	}
	if !d.p.injectPTY([]byte("\r")) {
		return gateErr(protocol.CodePaneDead, "", true,
			"pane %d rejected the re-sent enter: its child has exited or its PTY is closed", d.idx)
	}
	rep.resentEnter = true
	return nil
}

// sendBudget is THE upper bound on how long a gated send can take from the
// moment its delivery runs (protocol.SendBudget, §3.4). Ungated sends are not
// budgeted: their timings are today's.
func sendBudget(r sendRequest) time.Duration {
	submit := r.enter || (len(r.keys) > 0 && isEnterKey(r.keys[len(r.keys)-1]))
	s := protocol.SendShape{ReadyTimeoutMs: r.readyTimeoutMs, Keys: len(r.keys), Submit: submit}
	if r.mode == sendTyped {
		s.Typed, s.TypedWrites = true, len(typedWrites(r.text))
	}
	return protocol.SendBudget(s)
}
