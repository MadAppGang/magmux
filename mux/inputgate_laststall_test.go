package mux

// The final pre-Enter verify of a gated typed send, against a reader that
// takes every earlier write promptly and stalls on the LAST one. Between
// writes a box holding a strict prefix of what was written is a reader that
// has not caught up, and the send waits for it; the final verify must treat
// the same box the same way rather than conclude a mismatch once it has stood
// still for the settle interval.

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/protocol"
)

// lastStallReader draws every write the moment it reaches the child, except
// the write that completes `full`: the box keeps showing what it held before
// that write until `stall` after its arrival. A sampler records the child's
// bytes every millisecond.
type lastStallReader struct {
	full  string
	stall time.Duration
	mu    sync.Mutex
	hist  []lateSample
	stop  chan struct{}
}

func newLastStallReader(t *testing.T, log *byteLog, full string, stall time.Duration) *lastStallReader {
	r := &lastStallReader{full: full, stall: stall, stop: make(chan struct{})}
	r.hist = []lateSample{{at: time.Now(), got: ""}}
	go func() {
		tk := time.NewTicker(time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-tk.C:
			}
			got := log.String()
			r.mu.Lock()
			if got != r.hist[len(r.hist)-1].got {
				r.hist = append(r.hist, lateSample{at: time.Now(), got: got})
			}
			r.mu.Unlock()
		}
	}()
	t.Cleanup(func() { close(r.stop) })
	return r
}

// box is the newest sample the reader has drawn: an earlier write is drawn at
// once, the one that completes the text only after the stall.
func (r *lastStallReader) box(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	box := ""
	for _, s := range r.hist {
		lag := time.Duration(0)
		if strings.HasPrefix(s.got, r.full) {
			lag = r.stall
		}
		if now.Sub(s.at) >= lag {
			box = s.got
		}
	}
	return box
}

func (r *lastStallReader) check(want BoxExpect) BoxCheck {
	switch box := r.box(time.Now()); {
	case box == want.Exact:
		return verifiedBox(verifiedExact)
	case box == "":
		return BoxCheck{Readiness: readyNow(), Verdict: BoxEmpty, Detail: "the input box is empty"}
	default:
		return boxMismatchCheck(inputKey(box), "the box holds a prefix of what was typed", false)
	}
}

func TestAReaderThatStallsOnTheLastWriteIsWaitedFor(t *testing.T) {
	// REGRESSION: the final verify concluded text_mismatch 1 s after the box stopped changing while it still held the strict prefix a reader stalled on its last write had drawn, where the same box between writes is waited for — Fixed in /dev:fix session dev-fix-20261202-183247-bb56fb17
	text := strings.Repeat("abcdefghij", 7) // three typed writes: 32 + 32 + 6
	if n := len(evidencedWrites(typedWrites(text))); n != 3 {
		t.Fatalf("evidencedWrites(70 runes) = %d writes, the test assumes 3", n)
	}
	stall := verifyMax + time.Second
	var rd *lastStallReader
	g := &fakeGate{checkFn: func(want BoxExpect, _ int) BoxCheck { return rd.check(want) }}
	m, _, log := gatedMux(t, g)
	rd = newLastStallReader(t, log, text, stall)

	o := runSend(t, m, sendRequest{mode: sendTyped, text: text, enter: true, readyTimeoutMs: 15000})

	if o.err != nil {
		t.Fatalf("send after %v: %s/%s: %v; a reader still behind on the last write must be waited for to the deadline, as it is between writes", o.elapsed.Round(time.Millisecond), protocol.CodeOf(o.err), protocol.ReasonOf(o.err), o.err)
	}
	if got := log.settle(); got != text+"\r" {
		t.Errorf("the child received %q; want the text once and one Enter", got)
	}
	if o.elapsed < stall {
		t.Errorf("the send finished after %v, before the reader drew the last write (%v)", o.elapsed, stall)
	}
}
