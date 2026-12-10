package mux

// Screen → plain text.
//
// magmux has always had exactly one cell-walk that turns a Screen back into
// characters: the one inside selCopy, written for mouse selection. Anything
// else that wants text — an exit event's last line, an external observer
// asking what a pane looks like, a row read back out of the scrollback ring —
// needs the same walk, and a second copy of it would drift on the first
// wide-character or NUL-cell fix. So the walk lives here once, as rowText, and
// selCopy is one of its callers.
//
// Three readers now sit on it: rowsText (a rectangle of the live screen, which
// is what selection asks for), viewText (a screenful at a scrollback offset,
// which is what capture asks for), and through them selCopy and the socket.

import (
	"slices"
	"strings"
)

// rowsText extracts rows [y0,y1) columns [x0,x1] (inclusive of x1) as
// right-trimmed strings, using the cell walk selCopy has always used:
//
//   - a zero rune renders as a space (cells a child never wrote),
//   - Cont cells — the right half of a double-width character — are skipped,
//     so the rune is emitted once and the string is not padded to the cell
//     count,
//   - each line is right-trimmed of spaces.
//
// Bounds are clamped rather than rejected. Callers pass selection coordinates
// and pane geometry, both of which can outrun the buffer after a resize, and
// clamping is exactly what selCopy's `r < s.rows` / `c < s.cols` guards did.
//
// Caller must hold the owning pane's mu.
func (s *Screen) rowsText(y0, y1, x0, x1 int) []string {
	if y0 < 0 {
		y0 = 0
	}
	if y1 > s.rows {
		y1 = s.rows
	}
	if y1 > len(s.cells) {
		y1 = len(s.cells)
	}
	if x0 < 0 {
		x0 = 0
	}
	lines := make([]string, 0, maxInt(0, y1-y0))
	for r := y0; r < y1; r++ {
		end := x1
		if end > s.cols-1 {
			end = s.cols - 1
		}
		lines = append(lines, rowText(s.cells[r], x0, end))
	}
	return lines
}

// rowText is rowWalk with nothing recorded: the text alone, which is what
// selection, capture and the exit events want.
func rowText(row []Cell, x0, x1 int) string { return rowWalk(row, x0, x1, nil) }

// rowWalk is THE cell walk — the loop selCopy has always used, now that
// scrollback rows and the live frame stream are read by it too. It is extracted
// rather than duplicated for the reason stated at the top of this file: a second
// copy drifts on the first wide-character or NUL-cell fix, and history,
// selection and the stream disagreeing about what a row said is a bug nobody
// would look for.
//
// x1 is inclusive and both ends are clamped to the row. A SCROLLBACK row keeps
// the width it had when it was evicted (Screen.resize reflows nothing), so it
// can be wider or narrower than the screen showing it; clamping to len(row)
// here is what lets one walk serve both.
//
// st is optional. With nil this is exactly the walk it has always been. With one
// it also records the STYLE, as merged runs in cell columns, and the code-point
// indexes that occupy two cells — both of which only the frame encoder wants,
// and neither of which is worth a second pass over the row. Run columns are
// relative to x0, so a caller that walked a window gets runs in that window's
// coordinates.
func rowWalk(row []Cell, x0, x1 int, st *rowStyle) string {
	if x0 < 0 {
		x0 = 0
	}
	if x1 > len(row)-1 {
		x1 = len(row) - 1
	}
	var line strings.Builder
	n := 0 // code points written so far, which is what `wd` indexes
	for c := x0; c <= x1; c++ {
		cell := row[c]
		ch := cell.Ch
		if ch == 0 {
			ch = ' '
		}
		if !cell.Cont {
			line.WriteRune(ch)
			switch {
			case st == nil:
			case st.dimOnly:
				st.dim = append(st.dim, cell.Attr&AttrDim != 0)
				st.inv = append(st.inv, cell.Attr&AttrReverse != 0)
			case cell.Wide:
				st.wide = append(st.wide, n)
			}
			n++
		}
		if st != nil && !st.dimOnly {
			st.add(c-x0, cell)
		}
	}
	// Trailing spaces go, and the runs do NOT: a styled blank — a selection, a
	// filled status bar, a cleared line with a background — is real screen
	// content with no character in it, and a run that extends past the text is
	// how it survives the trim.
	text := strings.TrimRight(line.String(), " ")
	if st != nil && st.dimOnly {
		// The flags are trimmed in the same step as the text: every trimmed byte
		// is one ASCII space, i.e. one rune and one flag of each kind.
		trimmed := line.Len() - len(text)
		st.dim = st.dim[:len(st.dim)-trimmed]
		st.inv = st.inv[:len(st.inv)-trimmed]
	}
	return text
}

// viewText renders the screenful that is `off` rows above the live bottom: off
// 0 is the visible screen, off == s.rows is the screenful directly above it, and
// off == s.sbLen is the oldest history magmux still holds.
//
// It goes through Screen.viewRow, the same mapping renderPane paints and the
// scroll keys move, so what an agent reads back at a given offset is exactly
// what a human scrolled to that offset would see. Rows past the top of history
// come back as empty strings rather than being dropped, so the returned slice is
// always one screenful and a caller's row arithmetic does not change at the
// boundary.
//
// A history row is emitted at its FULL width, not the screen's: it is text that
// was printed, and truncating it to a window that has since been made narrower
// would lose characters that are still in the buffer.
//
// Caller must hold the owning pane's mu.
func (s *Screen) viewText(off int) []string {
	lines := make([]string, 0, maxInt(0, s.rows))
	for i := 0; i < s.rows; i++ {
		row := s.viewRow(off, i)
		if row == nil {
			lines = append(lines, "")
			continue
		}
		end := len(row) - 1
		if i-off >= 0 && end > s.cols-1 {
			end = s.cols - 1 // a live row is bounded by the screen, as ever
		}
		lines = append(lines, rowText(row, 0, end))
	}
	return lines
}

// PaneCapture is a screenful of a pane as text, plus the geometry needed to
// interpret it: an observer that does not know the pane is 40 columns wide
// cannot tell a wrapped line from a hard one.
//
// Offset / Scrollback / AtTop are what make a capture navigable. Offset is how
// far back this screenful was taken, Scrollback is how many rows of history
// exist above the live screen, and AtTop says the oldest of them is in view —
// so a caller walking backwards knows both how much further it can go and when
// it has arrived, without inferring either from a short answer.
type PaneCapture struct {
	Text       string
	Rows, Cols int
	CurY, CurX int
	Alt        bool
	Truncated  bool
	Offset     int
	Scrollback int
	AtTop      bool
}

// capture renders the pane's visible screen to plain text.
//
// stripBlankTail drops trailing blank rows *before* the lastN cut, so a 48-row
// alt screen holding 20 rows of content returns those 20 rather than 28 blanks
// and nothing else. lastN > 0 keeps the LAST N rows — an interactive session's
// prompt lives at the bottom — and Truncated says whether anything was dropped
// to make that fit. lastN <= 0 means the whole screen.
//
// Caller must NOT hold p.mu.
func (p *Pane) capture(lastN int, stripBlankTail bool) PaneCapture {
	return p.captureAt(0, lastN, stripBlankTail)
}

// captureAt is capture with a scrollback offset: `offset` rows further back than
// the live screen, 0 being the live screen itself.
//
// The offset counts ROWS, not screenfuls, and it is measured from the bottom of
// the live screen — so offset == Rows is the screenful directly above what is on
// display, and successive reads at Rows, 2*Rows, 3*Rows walk history backwards
// without overlap. It is clamped to the history that exists rather than
// rejected: a caller asking for 5000 rows back on a pane holding 300 gets the
// oldest screenful and AtTop, which is the answer it was going to have to
// discover anyway.
//
// Scrollback accumulates from the PRIMARY screen only, so an alternate-screen
// pane (Claude Code, vim, htop) reports Scrollback 0 and every offset returns
// the live screen. That is not a limitation to work around — it is what a
// terminal does, and for those panes the session's own transcript is the
// history that exists.
//
// Caller must NOT hold p.mu.
func (p *Pane) captureAt(offset, lastN int, stripBlankTail bool) PaneCapture {
	p.mu.Lock()
	out := PaneCapture{Alt: p.altMode}
	var lines []string
	if s := p.screen; s != nil {
		out.Rows, out.Cols = s.rows, s.cols
		out.CurY, out.CurX = s.curY, s.curX
		out.Scrollback = s.sbLen
		out.Offset = clamp(offset, 0, s.sbLen)
		out.AtTop = out.Offset >= s.sbLen
		lines = s.viewText(out.Offset)
	}
	p.mu.Unlock()

	// Everything below is pure string work on our own slice, so it runs with
	// the pane unlocked — a capture must never hold p.mu while the read loop
	// wants it.
	if stripBlankTail {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
	}
	if lastN > 0 && len(lines) > lastN {
		lines = lines[len(lines)-lastN:]
		out.Truncated = true
	}
	out.Text = strings.Join(lines, "\n")
	return out
}

// styledRow is one LIVE viewport row: its text and, PER RUNE, whether that
// rune is FAINT (SGR 2). The Claude screen reader needs the second half
// because Claude draws its input-box placeholders (`Try "…"`, `Press up to
// edit queued messages`) and its queued-message hint in faint text, and a
// placeholder read as typed text is a box that never looks empty. Inverse
// (SGR 7) is recorded beside it for the same reader: without a native cursor
// Claude draws its own as an inverse cell, over a placeholder's first rune
// included (fakeCursorPlaceholder).
//
// len(Faint) == len(Inverse) == utf8.RuneCountInString(Text) for every row
// tailView builds, by construction: the flags are recorded inside rowWalk, one
// per emitted rune, and right-trimmed together with the text. There is no
// column → rune mapping anywhere, so none can overrun on a wide character. A
// row built by hand may leave Inverse nil; every reader treats a missing flag
// as false.
type styledRow struct {
	Text    string
	Faint   []bool
	Inverse []bool
}

// tailView is what one locked read of a pane hands a screen reader: the rows,
// the geometry they were laid out at, and the bracketed-paste mode read in the
// same critical section (readiness rule i must not combine a screen from one
// moment with a mode from another).
type tailView struct {
	Rows         []styledRow
	Cols         int
	BracketPaste bool
	// Cursor is where the child parked its cursor, read in the same critical
	// section as the rows.
	Cursor viewCursor
	// Live is the index of the first LIVE row: the rows before it are
	// scrollback read above the viewport (tailViewHistory). 0 for tailView.
	Live int
}

// viewCursor is the cursor of one tailView. Row indexes the view's Rows and
// Col is the cell column. Known is false when the pane has no screen, the
// child hid the cursor (DECTCEM, which Claude Code does while it draws a
// frame), or the cursor sits above the rows the view returned; a reader must
// then treat the cursor as unknown, never as row 0 column 0.
type viewCursor struct {
	Row, Col int
	Known    bool
}

// tailRows copies the LIVE screen's last n rows (n <= 0: every row). Offset 0,
// never scrollback, whatever the human scrolled to — like the stream, it
// reports what the child drew, not what somebody is looking at.
//
// Takes p.mu itself; caller must NOT hold it. The rows are copied to strings
// under the lock and every byte of parsing happens after release.
func (p *Pane) tailRows(n int) []styledRow { return p.tailView(n).Rows }

// tailView is tailRows plus the facts read in the same critical section.
// Caller must NOT hold p.mu.
func (p *Pane) tailView(n int) tailView {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := tailView{BracketPaste: p.bracketPaste}
	s := p.screen
	if s == nil {
		return out
	}
	out.Cols = s.cols
	start := 0
	if n > 0 && n < s.rows {
		start = s.rows - n
	}
	if !p.curHidden && s.curY >= start && s.curY < s.rows {
		out.Cursor = viewCursor{Row: s.curY - start, Col: s.curX, Known: true}
	}
	out.Rows = make([]styledRow, 0, s.rows-start)
	for i := start; i < s.rows; i++ {
		out.Rows = append(out.Rows, styledRowOf(s, i, false))
	}
	return out
}

// tailViewHistory is tailView(0) with up to maxHistory scrollback rows read
// above the viewport, oldest first, in the SAME critical section: Live is the
// number of history rows, and the cursor row is moved down by it. A history
// row keeps the width it was printed at, and is walked to its own end: a row
// printed before the pane narrowed is read whole.
//
// Caller must NOT hold p.mu.
func (p *Pane) tailViewHistory(maxHistory int) tailView {
	return p.tailViewHistoryUntil(maxHistory, nil)
}

// tailViewHistoryUntil is tailViewHistory that reads history NEWEST first and
// stops early: after each history row it asks stop(row, newer), newer being
// the row directly below it (the viewport's first row for the newest), and a
// true answer ends the walk with that row included. maxHistory still bounds
// it. One critical section, as tailViewHistory.
//
// Caller must NOT hold p.mu.
func (p *Pane) tailViewHistoryUntil(maxHistory int, stop func(row, newer styledRow) bool) tailView {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := tailView{BracketPaste: p.bracketPaste}
	s := p.screen
	if s == nil {
		return out
	}
	out.Cols = s.cols
	live := make([]styledRow, 0, s.rows)
	for i := 0; i < s.rows; i++ {
		live = append(live, styledRowOf(s, i, false))
	}
	limit := min(max(maxHistory, 0), s.sbLen)
	var hist []styledRow // newest first
	for i := -1; i >= -limit; i-- {
		row := styledRowOf(s, i, true)
		newer := styledRow{}
		if len(hist) > 0 {
			newer = hist[len(hist)-1]
		} else if len(live) > 0 {
			newer = live[0]
		}
		hist = append(hist, row)
		if stop != nil && stop(row, newer) {
			break
		}
	}
	slices.Reverse(hist)
	out.Live = len(hist)
	if !p.curHidden && s.curY >= 0 && s.curY < s.rows {
		out.Cursor = viewCursor{Row: s.curY + out.Live, Col: s.curX, Known: true}
	}
	out.Rows = append(hist, live...)
	return out
}

// styledRowOf is row i of s at offset 0 (negative i: scrollback) as a screen
// reader sees it: a live row to the screen's width, a history row (whole) to
// its own. Caller holds the pane's mu.
func styledRowOf(s *Screen, i int, whole bool) styledRow {
	row := s.viewRow(0, i)
	if row == nil {
		return styledRow{}
	}
	end := s.cols - 1
	if whole {
		end = len(row) - 1
	}
	st := rowStyle{dimOnly: true}
	text := rowWalk(row, 0, end, &st)
	return styledRow{Text: text, Faint: st.dim, Inverse: st.inv}
}
