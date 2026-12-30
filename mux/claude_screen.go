package mux

// ── the Claude Code screen reader ────────────────────────────────────────────
//
// A pure function over styled rows (Pane.tailRows): where the input box is and
// what it holds, which rows above it are the user's own prompts, and whether a
// dialog has replaced the box. It reads cells, so it can be wrong only in the
// direction its callers can survive — a box it cannot find is a pane that is
// not ready, never one that is.
//
// Every shape below is pinned on real Claude Code 2.1.301 captures
// (testdata/claude-screens), and two of the facts they settled shape the code
// more than the design's sketch did:
//
//   - Claude writes the box's `❯` followed by a NO-BREAK SPACE (U+00A0), and its
//     history entries' `❯` followed by an ordinary space. Both are accepted.
//   - Claude's placeholders (`Try "…"`, `Press up to edit queued messages`) are
//     SGR 2 faint; the queued-message hint is NOT faint (a grey colour), so it
//     is excluded by name, not by attribute. Under NO_COLOR (2.1.334, s8) the
//     placeholder carries no attribute at all, and the parked cursor plus the
//     placeholder's shape is what tells it from text (placeholderAt).
//   - Without a native cursor (2.1.334, s9, s10) Claude hides the terminal's
//     cursor and draws its own as an INVERSE cell, so a placeholder's first
//     rune is inverse rather than faint and the rest faint; that shape is the
//     placeholder (fakeCursorPlaceholder). Typed text keeps the inverse cell
//     after it, or at or inside it with the text around it not faint.

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// claudeScreen is one parse of a Claude Code screen.
type claudeScreen struct {
	BoxVisible bool
	// BoxText is the typed text: the ❯ row and its continuation rows, the
	// two-space indent removed, FAINT runes dropped, each row right-trimmed,
	// joined by "\n". "" = empty, or a placeholder only.
	BoxText string
	BoxKey  string // inputKey(BoxText)
	// BoxShell: the box's glyph is `!`, bash mode (s7). The `!` that switched
	// the mode is not in BoxText.
	BoxShell bool
	// BoxAbove / BoxBelow: rows of the box the fullscreen renderer hides
	// above / below its visible window, from the `↑ N more` top rule and the
	// `↓ N more` lower rule; 0 = none. With BoxAbove > 0 the `❯` row is
	// hidden, so BoxText is the visible window only (each row's two-space
	// indent removed, faint runes dropped), BoxShell is false (the glyph is
	// unknowable) and no placeholder rule applies.
	BoxAbove, BoxBelow int
	BoxPastes          []int // N of every `[Pasted text #N` token inside BoxText
	Insert             bool  // `-- INSERT --` on a row BELOW the box's lower rule
	Working            bool  // a spinner row (`✻ Verb… (…)`) just above the box's top rule
	// Dialog is "" | permission | question | plan | select | trust | bypass |
	// api_key | onboarding. Read only when no box is visible, and only inside
	// the dialog region.
	Dialog      string
	Dismissable bool          // a dialog Escape declines (its `Esc to cancel` row, or a plan dialog)
	Prompts     []promptEntry // USER-PROMPT entries above the box, top to bottom
	MaxPaste    int           // largest N of any `[Pasted text #N` token in the box or the entries

	// conv is the conversation region (every row above the box's top rule):
	// where acceptance finds the top of the conversation and a scrolled-off
	// entry's tail.
	conv []styledRow
	// spinnerRows are the conv indexes of the rows that set Working: the
	// region's ONE volatile row class besides faint runes (convKey).
	spinnerRows []int
	// boxRaw is the box's rows between its two rules exactly as drawn (every
	// rune, faint included), joined by "\n": what boxWindow compares.
	boxRaw string
}

// boxHolds reports whether the box holds anything: visible text, or rows a
// scrolled box hides. A box scrolled past either edge is never empty, whatever
// its window shows: the label proves rows are hidden. Every "is the box
// empty" decision goes through it.
func boxHolds(sc claudeScreen) bool {
	return sc.BoxText != "" || sc.BoxAbove > 0 || sc.BoxBelow > 0
}

// boxWindow is the box's on-screen state as one string: the hidden-row counts
// and the window's rows as drawn. Two reads of a box that did not move give
// the same string; a scrolled state never equals an unscrolled one. "" only
// when no box is visible.
func boxWindow(sc claudeScreen) string {
	if !sc.BoxVisible {
		return ""
	}
	return fmt.Sprintf("↑%d ↓%d\n%s", sc.BoxAbove, sc.BoxBelow, sc.boxRaw)
}

// promptEntry is one user prompt as Claude shows it in the conversation: a `❯`
// row at column 0 plus its continuation rows.
type promptEntry struct {
	Text string // joined like BoxText
	Key  string // inputKey(Text)
	// RenderedKey is renderedKey(Text): Claude renders markdown in history,
	// so this, not Key, is what acceptance compares (F10).
	RenderedKey string
	Paste       int  // N when Text begins with `[Pasted text #N`; 0 otherwise
	Queued      bool // the F9 hint row `ctrl+x ctrl+s to send now` followed it
	// Shell: a bash-mode entry, `! cmd` (s7). Evidence only for a bash-mode
	// send, and a `❯` entry never is for one (matches).
	Shell bool
	// row/end: the screen rows of its `❯` row and of its last row (the
	// queued hint, when it has one). Acceptance reads a scrolled entry's
	// rows with them.
	row, end int
}

const (
	// dialogRegionMax bounds the dialog region in NON-EMPTY rows. In the
	// 2.1.301 captures the permission marker is the 8th from the bottom; a
	// trust dialog re-wrapped to 40 columns ends its (split) marker on the
	// 11th–12th. It bounds the region the flattened match runs over too.
	dialogRegionMax = 14
	// inputKeyMax bounds every comparison: a longer text is keyed on its first
	// inputKeyMax bytes plus its non-space rune count.
	inputKeyMax = 64 << 10
	// historyMatchMin is the shortest entry key that may match by prefix
	// (acceptance, for a history row Claude abbreviates). 2.1.301 does not
	// abbreviate (testdata: history-long-prompt), so equality is the measured
	// case and this branch only widens it to a long, exact prefix.
	historyMatchMin = 48
)

var (
	pasteTokenRe = regexp.MustCompile(`\[Pasted text #([0-9]+)`)
	// toolRowRe is the `Tool(…)` shape of a tool-call row. It ends a user
	// entry whether or not the row's blinking ⏺ is showing (r3 H3).
	toolRowRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]*\(`)
	// queuedHintRe is the F9 hint under a queued (mid-turn) prompt.
	queuedHintRe = regexp.MustCompile(`^\s*ctrl\+x ctrl\+s to send now\s*$`)
	// optionRowRe is a numbered dialog option, optionally under the cursor.
	optionRowRe = regexp.MustCompile(`^\s*(❯\s*)?1\.\s`)
	// cursorRowRe is a boot dialog's selected option (`❯ No, exit`).
	cursorRowRe = regexp.MustCompile(`^\s*❯\s+\S`)
	// boxOptionRe is a ❯ row shaped like a dialog option (`❯ 1. Red`).
	boxOptionRe = regexp.MustCompile(`^❯\s[0-9]+\.\s`)
	// selectFooterRe is the footer of Claude's selection dialogs; under a
	// box-shaped region it says the region is a dialog, not the box.
	selectFooterRe = regexp.MustCompile(`Enter to (select|confirm)\b`)
	// spinnerRe is Claude's working row: a glyph, a capitalised verb ending in
	// an ellipsis, and usually a parenthesised status.
	spinnerRe = regexp.MustCompile(`^[·✢✳✶✻✽*●∗]\s+[A-Z][\w'-]*…`)
	// scrolledAboveRe / scrolledBelowRe are the box rules of the fullscreen
	// renderer when the box holds more rows than it shows (s11): a rule
	// labelled with the number of wrapped rows hidden above / below. The top
	// rule may also carry the session's agent or session name, closed by
	// dashes; in a narrow pane no dash is left between the two labels. The
	// lower rule never carries a name (s13, s14).
	scrolledAboveRe = regexp.MustCompile(`^─+ ↑ ([0-9]+) more (?:─+|─* \S.* ─+)\s*$`)
	scrolledBelowRe = regexp.MustCompile(`^─+ ↓ ([0-9]+) more ─+\s*$`)
)

// scrolledCount is N of a scrolled box's rule as re reads it (`─── ↑ N more ───`,
// the top one with or without a name after the label), 0 when the row is not
// one.
func scrolledCount(r styledRow, re *regexp.Regexp) int {
	m := re.FindStringSubmatch(strings.ReplaceAll(r.Text, " ", " "))
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// claudeDialogMarkers is THE dialog table, for Claude Code 2.1.301
// (testdata/claude-screens s2, s5) and the three boot dialogs of 2.1.290
// (claudish's captures, testdata/claude-screens/claudish-*); cross-checked
// against claudish's screen-classifier (packages/cli/src/pane/
// screen-classifier.ts, CHOICE_DIALOGS / NAMED_DIALOGS / SELECT_FOOTER).
//
// A kind matches only on its marker AND its anchor, both inside the dialog
// region. Order matters: the boot dialogs carry the generic select footer
// (`Enter to confirm · Esc to cancel`), so `select` is last.
//
// Markers run over the FLATTENED region (parseDialog), so one may span rows,
// and the two with a gap in them are bounded and lazy (`.{0,300}?`, claudish's
// bound) rather than `.*`: a lazy gap ends at the NEAREST `?` / `Esc to
// cancel`, so a match can never stitch a marker's head to a tail several rows
// further down when a nearer one exists, and 300 bytes is ~8 rows at 40
// columns — room for a long wrapped file name and no more. A match that fit
// one row before still fits: the gap only got an upper bound. No row-count
// limit is added on top: the anchor already ties the match's END row to the
// option, cursor or bottom rows, and the region itself stops at the rule.
var claudeDialogMarkers = []struct {
	kind   string
	marker *regexp.Regexp
	anchor dialogAnchor
}{
	{"permission", regexp.MustCompile(`Do you want to (proceed|create|make this edit to|overwrite|delete)\b.{0,300}?\?`), anchorOptionBelow},
	{"plan", regexp.MustCompile(`Would you like to proceed\?`), anchorOptionBelow},
	{"question", regexp.MustCompile(`Enter to select · ↑/↓ to navigate`), anchorBottomRows},
	{"trust", regexp.MustCompile(`Is this a project you created or one you trust`), anchorCursorRow},
	{"bypass", regexp.MustCompile(`running in Bypass Permissions mode`), anchorCursorRow},
	{"api_key", regexp.MustCompile(`Detected a custom API key in your environment`), anchorCursorRow},
	{"onboarding", regexp.MustCompile(`Choose the text style`), anchorCursorRow},
	{"select", regexp.MustCompile(`Enter to (confirm|select)\b.{0,300}?Esc to cancel`), anchorBottomRows},
}

type dialogAnchor int

const (
	anchorOptionBelow dialogAnchor = iota // a `1.` option row within the 2 rows below the marker
	anchorBottomRows                      // the marker is one of the region's bottom 2 rows
	anchorCursorRow                       // a `❯ <option>` row anywhere in the region
)

// dismissableDialogs are the kinds an Escape DECLINES: only the NAMED,
// measured ones. Boot dialogs are never among them — Escape on the trust
// prompt exits Claude — and neither is the `select` catch-all, because the
// boot dialogs carry its very footer: a trust prompt a later Claude rewords
// falls through to `select`, and Escaping it would end the session instead of
// declining anything (review M5a). `select` is reported and waited out.
var dismissableDialogs = map[string]bool{"permission": true, "question": true, "plan": true}

// dismissableWithoutHint are the dismissable kinds whose dialog carries NO
// `Esc to cancel` row, so the hint cannot be what proves Escape declines them.
// The 2.1.301 plan dialog (ExitPlanMode, "Would you like to proceed?") is one:
// measured, Escape closes it, Claude stays in plan mode, nothing is approved,
// and the input box returns (s5-insert-plan, after-escape-plan). Its marker
// and its option-row anchor are what identify it instead.
var dismissableWithoutHint = map[string]bool{"plan": true}

// inputKey is THE normaliser, used on BOTH sides of every comparison: every
// rune for which unicode.IsSpace holds is removed, and nothing else. Wrap
// positions, newline rendering, continuation indentation, the NBSP after the
// box's ❯ and the pane's width therefore cannot cause a mismatch, and any lost
// non-space rune does. A key over inputKeyMax bytes keeps its first
// inputKeyMax bytes plus its total non-space rune count, so a huge paste costs
// a bounded comparison. The bound is applied AFTER whitespace is removed, so
// the bounded key is as wrap-independent as the unbounded one.
func inputKey(s string) string { return normaliseKey(s, keyRaw) }

// renderedKey is inputKey in its RENDERED mode, for one comparison only: a
// HISTORY entry against the text a send verified or sent. Claude renders
// markdown in the history copy of a user prompt and shows the raw text in the
// box (research F10, testdata s6-markdown): `code` → code, “x“ → x,
// **b** → b, *i* → i, ~~s~~ → s, while `_u_`, links, tags, `a\*b` and
// mid-line `#`/`>`/`-`/`1.` are kept as typed. So the three delimiter runes
// '`', '*' and '~' are removed as well, from BOTH sides. Everything else —
// the box verify above all, which must stay exact against the raw box, the
// box-still-holds-it check and the transcript (which stores the raw text) —
// keeps inputKey.
func renderedKey(s string) string { return normaliseKey(s, keyRendered) }

// keyMode selects inputKey's two forms; normaliseKey is their one body.
type keyMode uint8

const (
	keyRaw      keyMode = iota // whitespace removed
	keyRendered                // whitespace and the markdown delimiters removed
)

// isMarkdownDelim: the runes Claude's history rendering drops (F10).
func isMarkdownDelim(r rune) bool { return r == '`' || r == '*' || r == '~' }

func normaliseKey(s string, mode keyMode) string {
	var b strings.Builder
	n, over := 0, false
	for _, r := range s {
		if unicode.IsSpace(r) || (mode == keyRendered && isMarkdownDelim(r)) {
			continue
		}
		n++
		if !over && b.Len()+utf8.RuneLen(r) > inputKeyMax {
			over = true
		}
		if !over {
			b.WriteRune(r)
		}
	}
	if over {
		b.WriteString("\x00")
		b.WriteString(strconv.Itoa(n))
	}
	return b.String()
}

// isRuleRow: a row whose longest run of `─` is at least max(20, ⌈0.6·cols⌉)
// runes. It may carry a label.
func isRuleRow(text string, cols int) bool {
	need := ruleNeed(cols)
	run, best := 0, 0
	for _, r := range text {
		if r == '─' {
			run++
			if run > best {
				best = run
			}
		} else {
			run = 0
		}
	}
	return best >= need
}

// isBoxRule is a rule row starting at column 0, which is how Claude draws the
// box's two rules. Dialog sections indent theirs.
func isBoxRule(r styledRow, cols int) bool {
	return strings.HasPrefix(r.Text, "─") && isRuleRow(r.Text, cols)
}

// ruleNeed is the rule threshold at cols: max(20, ⌈0.6·cols⌉) dashes.
func ruleNeed(cols int) int {
	return max((cols*6+9)/10, 20)
}

// isScrolledRule is a box rule of a scrolled box: exactly the `↑ N more` /
// `↓ N more` label (scrolledCount), plus the optional agent or session name on
// the top rule, at column 0, measured by its TOTAL count of `─`, because in a
// narrow pane the labels split the run below the threshold. Same threshold as
// isRuleRow, OR a row drawn across the pane (at least cols-1 runes, trailing
// spaces trimmed): in a pane under about 35 columns the label alone leaves
// fewer dashes than the threshold, and the label's exact shape is what tells
// it from text there.
func isScrolledRule(r styledRow, cols int) bool {
	if scrolledCount(r, scrolledAboveRe) == 0 && scrolledCount(r, scrolledBelowRe) == 0 {
		return false
	}
	if !strings.HasPrefix(r.Text, "─") {
		return false
	}
	return strings.Count(r.Text, "─") >= ruleNeed(cols) ||
		utf8.RuneCountInString(strings.TrimRight(r.Text, " ")) >= cols-1
}

// promptRowStart recognises a prompt row: a `❯` — or, in bash mode, a `!` —
// at column 0 followed by one space (or the NBSP Claude writes in the box),
// and returns how many runes to skip to reach the text. shell is true for the
// `!` glyph.
//
// The `!` glyph is measured (s7-bashmode): a `!` typed as the first character
// of an empty box is CONSUMED as a mode switch and replaces the `❯`, in the box
// (`!` + NBSP) and in the history entry (`! ` + space). It is never box text.
func promptRowStart(r styledRow) (skip int, shell, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(r.Text, "❯"):
		rest = r.Text[len("❯"):]
	case strings.HasPrefix(r.Text, "!"):
		rest, shell = r.Text[1:], true
	default:
		return 0, false, false
	}
	if rest == "" {
		return 1, shell, true
	}
	c, _ := utf8.DecodeRuneInString(rest)
	if c == ' ' || c == ' ' {
		return 2, shell, true
	}
	return 0, false, false
}

// visibleText is r.Text with its first `skip` runes and every FAINT rune
// dropped, right-trimmed of spaces and NBSPs.
func visibleText(r styledRow, skip int) string {
	var b strings.Builder
	i := 0
	for _, c := range r.Text {
		if i >= skip && (i >= len(r.Faint) || !r.Faint[i]) {
			b.WriteRune(c)
		}
		i++
	}
	return strings.TrimRight(b.String(), "  ")
}

// allFaint reports whether every non-space rune of r is faint.
func allFaint(r styledRow) bool {
	seen := false
	i := 0
	for _, c := range r.Text {
		if !unicode.IsSpace(c) {
			if i >= len(r.Faint) || !r.Faint[i] {
				return false
			}
			seen = true
		}
		i++
	}
	return seen
}

// plain is r.Text with NBSPs as spaces, for the regexes (RE2's \s is ASCII).
func plain(r styledRow) string { return strings.ReplaceAll(r.Text, " ", " ") }

func pasteNs(s string) []int {
	var ns []int
	for _, m := range pasteTokenRe.FindAllStringSubmatch(s, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			ns = append(ns, n)
		}
	}
	return ns
}

// joinRows builds BoxText / an entry's Text: the first row after its `❯ `,
// each later row without its two-space indent, faint runes dropped, joined by
// "\n", trailing blank lines dropped.
func joinRows(first styledRow, firstSkip int, rest []styledRow) string {
	parts := []string{visibleText(first, firstSkip)}
	for _, r := range rest {
		skip := 0
		if strings.HasPrefix(r.Text, "  ") {
			skip = 2
		}
		parts = append(parts, visibleText(r, skip))
	}
	return strings.TrimRight(strings.Join(parts, "\n"), "\n")
}

// parseClaudeScreen reads one screen with the cursor UNKNOWN. cols is the pane
// width the rows were laid out at (the rule threshold depends on it). Without a
// cursor, a placeholder Claude drew with no faint attribute reads as text
// (placeholderAt).
func parseClaudeScreen(rows []styledRow, cols int) claudeScreen {
	return parseClaudeRows(rows, cols, viewCursor{})
}

// parseClaudeView reads one locked read of a pane, its cursor included. Every
// production reader of a live pane's box goes through it.
func parseClaudeView(v tailView) claudeScreen {
	return parseClaudeRowsFrom(v.Rows, v.Cols, v.Cursor, v.Live)
}

// placeholderRe is the shape of Claude Code's empty-box suggestion.
var placeholderRe = regexp.MustCompile(`^Try ".*"$`)

// queuedBoxPlaceholder is the box's placeholder while prompts are queued.
const queuedBoxPlaceholder = "Press up to edit queued messages"

// placeholderAt reports whether a box's text, as left by the faint filter, is
// Claude Code's placeholder rather than typed text.
//
// The faint attribute is the first signal, and the only one when the cursor is
// unknown. Under NO_COLOR (and FORCE_COLOR=0) Claude draws the placeholder with
// no SGR attribute at all, so its runes survive visibleText. What Claude draws
// in every mode is its cursor: parked at the box text's FIRST column for a
// placeholder, after the text for typed text. So the rule is a conjunction: the
// cursor is known and sits on the prompt row at the column the text starts, the
// box is one row (a placeholder is truncated with an ellipsis, never wrapped),
// and the text has a placeholder's exact shape. The cursor alone is not enough
// (a one-rune box in vim NORMAL mode has its cursor there too), and the shape
// alone is not either (a typed `Try "x"` is real text).
//
// One typed screen is indistinguishable from a placeholder: text of exactly a
// placeholder's shape with the cursor moved to its start (Home). It is read as
// EMPTY. That fails safe: readiness lets a send type into it, and the
// pre-Enter verify then sees the old text plus the new, never what was typed,
// so Enter is withheld and the send reports a mismatch. Nothing is submitted.
//
// skip is the prompt glyph's width in runes, and so the text's first cell
// column: both glyphs (`❯`, `!`) and the NBSP after them are one column wide.
func placeholderAt(text string, cur viewCursor, top, bottom, skip int) bool {
	if !cur.Known || cur.Row != top+1 || cur.Col != skip || bottom != top+2 {
		return false
	}
	return text == queuedBoxPlaceholder || placeholderRe.MatchString(text)
}

// fakeCursorPlaceholder reports whether a one-row box is Claude Code's
// placeholder drawn under its OWN cursor.
//
// Unless it is told to use the terminal's cursor, Claude Code hides it
// (DECTCEM, never shown again) and draws a cursor of its own as an INVERSE
// cell. Over an empty box that cell is the placeholder's first rune: the
// placeholder is drawn as that rune inverse and the rest faint. The faint
// filter drops the rest and keeps the inverse rune, so without this rule the
// empty box reads as one letter of text; and the cursor is hidden, so
// placeholderAt cannot apply.
//
// The rule is a conjunction over the prompt row: the box is one row, the
// first rune after the prompt glyph (index skip) is inverse and not a space,
// and every other non-space rune after it is faint, of which there is at
// least one. Typed text, which Claude draws unattributed, fails it in every
// position the cursor can take: after the text the inverse cell is a trailing
// space; at or inside the text the inverse rune is followed by text that is
// not faint. Faint runes without an inverse first rune are left to the faint
// filter exactly as before.
//
// The shape of the faint text is deliberately NOT checked: Claude's suggested
// next prompt fills an empty box with arbitrary faint text, and it is drawn
// under the same cursor.
//
// One typed box is indistinguishable from a placeholder: a single typed rune
// with the cursor moved onto it and faint text Claude draws after it on the
// same row. It is read as EMPTY. That fails safe, as placeholderAt's one
// ambiguous screen does: the pre-Enter verify sees the old rune plus the new
// text, never what was typed, so Enter is withheld and nothing is submitted.
func fakeCursorPlaceholder(r styledRow, top, bottom, skip int) bool {
	if bottom != top+2 {
		return false
	}
	faintRest := false
	i := 0
	for _, c := range r.Text {
		switch {
		case i < skip:
		case i == skip:
			if unicode.IsSpace(c) || i >= len(r.Inverse) || !r.Inverse[i] {
				return false
			}
		case unicode.IsSpace(c):
		case i >= len(r.Faint) || !r.Faint[i]:
			return false
		default:
			faintRest = true
		}
		i++
	}
	return faintRest
}

func parseClaudeRows(rows []styledRow, cols int, cur viewCursor) claudeScreen {
	return parseClaudeRowsFrom(rows, cols, cur, 0)
}

// parseClaudeRowsFrom parses rows whose first `live` rows are scrollback read
// above the viewport (tailView.Live). The box is read from every row, so a box
// whose top scrolled into history is read whole; the conversation (conv,
// Prompts, Working) only from LIVE rows above the box's top rule, so a box
// that fills the viewport leaves no conversation.
func parseClaudeRowsFrom(rows []styledRow, cols int, cur viewCursor, live int) claudeScreen {
	var sc claudeScreen
	live = min(max(live, 0), len(rows))
	box, ok := findBox(rows, cols)
	if ok {
		top, bottom := box.top, box.bottom
		sc.BoxVisible = true
		sc.BoxAbove, sc.BoxBelow = box.above, box.below
		raw := make([]string, 0, bottom-top-1)
		for _, r := range rows[top+1 : bottom] {
			raw = append(raw, r.Text)
		}
		sc.boxRaw = strings.Join(raw, "\n")
		if box.above > 0 {
			// The ❯ row is hidden above the window: every visible row is a
			// continuation row.
			sc.BoxText = joinRows(rows[top+1], indentOf(rows[top+1]), rows[top+2:bottom])
		} else {
			skip, shell, _ := promptRowStart(rows[top+1])
			sc.BoxShell = shell
			sc.BoxText = joinRows(rows[top+1], skip, rows[top+2:bottom])
			if placeholderAt(sc.BoxText, cur, top, bottom, skip) || fakeCursorPlaceholder(rows[top+1], top, bottom, skip) {
				sc.BoxText = ""
			}
		}
		sc.BoxKey = inputKey(sc.BoxText)
		sc.BoxPastes = pasteNs(sc.BoxText)
		for _, r := range rows[bottom+1:] {
			if strings.Contains(r.Text, "-- INSERT --") {
				sc.Insert = true
			}
		}
		if top > live {
			sc.conv = rows[live:top]
			for i := top - 1; i >= live && i >= top-3; i-- {
				if spinnerRe.MatchString(strings.TrimLeft(plain(rows[i]), " ")) {
					sc.Working = true
					sc.spinnerRows = append(sc.spinnerRows, i-live)
				}
			}
			sc.Prompts = parsePromptEntries(sc.conv)
		}
	} else {
		sc.Dialog, sc.Dismissable = parseDialog(rows[live:], cols)
	}
	for _, n := range sc.BoxPastes {
		sc.MaxPaste = max(sc.MaxPaste, n)
	}
	for _, e := range sc.Prompts {
		for _, n := range pasteNs(e.Text) {
			sc.MaxPaste = max(sc.MaxPaste, n)
		}
	}
	return sc
}

// indentOf is 2 for a continuation row (two-space indent), else 0.
func indentOf(r styledRow) int {
	if strings.HasPrefix(r.Text, "  ") {
		return 2
	}
	return 0
}

// convKey is the conversation region's content as a submit would change it:
// every row above the box's top rule except the parser's spinner rows, each
// as visibleText (faint runes dropped, right-trimmed), blank rows skipped,
// joined by "\n". The spinner row animates every frame of a turn (glyph,
// seconds, token count) and faint text is placeholder and hint, so neither is
// content; Working is how a spinner APPEARING is seen instead. Blank rows only
// pad the region to the box, so a row shift is not a change. Everything else
// — a `❯` entry, a queued entry and its hint, assistant output, the row under
// the spinner — is compared as drawn.
func convKey(sc claudeScreen) string {
	var b strings.Builder
	for i, r := range sc.conv {
		if slices.Contains(sc.spinnerRows, i) {
			continue
		}
		t := visibleText(r, 0)
		if strings.TrimSpace(t) == "" {
			continue
		}
		b.WriteString(t)
		b.WriteByte('\n')
	}
	return b.String()
}

// boxSpan is where findBox found the box: the rows of its two rules, and the
// rows the fullscreen renderer hides above and below its window.
type boxSpan struct {
	top, bottom  int
	above, below int
}

// findBox scans from the bottom up for the box: a column-0 rule, directly
// above it zero or more continuation rows (two-space indent, or blank: a typed
// empty line), above those a `❯` row, and directly above that a second
// column-0 rule. All of it must hold. The lowest such structure wins.
//
// A box taller than the fullscreen renderer lets it be scrolls inside a fixed
// window (s11): its top rule reads `─── ↑ N more ───`, with the agent or
// session name before the closing dash when there is one (s13, s14), and the
// `❯` row is hidden above it, so that rule directly above one or more
// continuation rows is a box too. A lower rule reading `─── ↓ N more ───`
// hides rows below the window. Both counts are recorded; nothing else about
// either shape changes.
//
// A box-shaped selection dialog — `❯ 1. Red` with numbered options under a
// rule — is refused when its `Enter to select|confirm` footer is below the
// lower rule (captures, fact 4): the ❯ row's option shape alone is not enough,
// because a user may type a numbered list.
func findBox(rows []styledRow, cols int) (boxSpan, bool) {
	for b := len(rows) - 1; b >= 2; b-- {
		if !isBoxRule(rows[b], cols) && !isScrolledRule(rows[b], cols) {
			continue
		}
		j := b - 1
		for j > 0 && (rows[j].Text == "" || strings.HasPrefix(rows[j].Text, "  ")) {
			j--
		}
		below := scrolledCount(rows[b], scrolledBelowRe)
		if above := scrolledCount(rows[j], scrolledAboveRe); above > 0 && j < b-1 && isScrolledRule(rows[j], cols) {
			return boxSpan{top: j, bottom: b, above: above, below: below}, true
		}
		if _, _, isPrompt := promptRowStart(rows[j]); !isPrompt || j == 0 || !isBoxRule(rows[j-1], cols) {
			continue
		}
		if boxOptionRe.MatchString(plain(rows[j])) && footerBelow(rows[b+1:]) {
			continue
		}
		return boxSpan{top: j - 1, bottom: b, below: below}, true
	}
	return boxSpan{}, false
}

func footerBelow(rows []styledRow) bool {
	for _, r := range rows {
		if selectFooterRe.MatchString(plain(r)) {
			return true
		}
	}
	return false
}

// parsePromptEntries finds the USER-PROMPT entries in the conversation region
// (every row above the box's top rule). An entry starts at a non-faint `❯` in
// column 0 followed by a space, and continues over rows that begin with
// exactly two spaces, whose first non-space rune is not ⎿ or ⏺, that are not a
// `Tool(…)` row, not entirely faint and not the queued hint. Claude puts
// assistant text after `⏺`, tool output under `⎿` and spinners behind their
// own glyph, so none of them can put a `❯` in column 0; a model writing `❯` in
// its prose has it after `⏺ ` or on an indented row.
func parsePromptEntries(region []styledRow) []promptEntry {
	var out []promptEntry
	for i := 0; i < len(region); i++ {
		skip, shell, ok := promptRowStart(region[i])
		if !ok || (len(region[i].Faint) > 0 && region[i].Faint[0]) {
			continue
		}
		first := region[i]
		j := i + 1
		queued := false
		for ; j < len(region); j++ {
			r := region[j]
			if queuedHintRe.MatchString(plain(r)) {
				queued = true
				break
			}
			if !continuesEntry(r) {
				break
			}
		}
		text := joinRows(first, skip, region[i+1:j])
		e := promptEntry{Text: text, Key: inputKey(text), RenderedKey: renderedKey(text), Queued: queued, Shell: shell,
			row: i, end: j - 1}
		if queued {
			e.end = j // the hint row
		}
		if m := pasteTokenRe.FindStringSubmatchIndex(text); m != nil && m[0] == 0 {
			e.Paste, _ = strconv.Atoi(text[m[2]:m[3]])
		}
		out = append(out, e)
		i = j - 1
	}
	return out
}

func continuesEntry(r styledRow) bool {
	t := plain(r)
	if !strings.HasPrefix(t, "  ") || strings.HasPrefix(t, "   ") {
		return false
	}
	body := t[2:]
	if strings.HasPrefix(body, "⎿") || strings.HasPrefix(body, "⏺") || toolRowRe.MatchString(body) {
		return false
	}
	return !allFaint(r)
}

// parseDialog reads the dialog region: from the bottom non-empty row upward,
// ending at the first rule row (any rule, indented or not) or after
// dialogRegionMax non-empty rows. Conversation history is above it by
// construction, and the caller reads it only when no box is visible, so a
// model writing "Do you want to proceed?" cannot produce a dialog.
//
// The markers are matched against the region FLATTENED (flattenRegion), not
// row by row: at 40 columns Claude wraps them — the question footer as
// `Enter to select · ↑/↓ to navigate · Esc` over `to cancel`, and the trust
// and api_key markers (45–46 runes) cannot fit one row under the dialog's
// 1-space indent at all. Flattening changes only what a marker can SEE; the
// region boundary is the same rows as before, so it never reaches past the
// rule into history. A match belongs to the row it ENDS on, and that row is
// what the anchor is checked against; every match of a marker is tried, in
// table order. The hint counts when an `Esc to cancel` ends on one of the
// bottom two rows, which is where a footer wrapped once puts it.
func parseDialog(rows []styledRow, cols int) (kind string, dismissable bool) {
	var region []string // bottom-up, non-empty rows only
	for i := len(rows) - 1; i >= 0 && len(region) < dialogRegionMax; i-- {
		t := strings.TrimRight(plain(rows[i]), " ")
		if t == "" {
			continue
		}
		if isRuleRow(t, cols) {
			break
		}
		region = append(region, t)
	}
	if len(region) == 0 {
		return "", false
	}
	fr := flattenRegion(region)
	escHint := false
	for _, m := range escHintRe.FindAllStringIndex(fr.text, -1) {
		if fr.endRow(m) < 2 {
			escHint = true
		}
	}
	for _, d := range claudeDialogMarkers {
		for _, m := range d.marker.FindAllStringIndex(fr.text, -1) {
			if !anchored(d.anchor, region, fr.endRow(m)) {
				continue
			}
			return d.kind, dismissableDialogs[d.kind] && (escHint || dismissableWithoutHint[d.kind])
		}
	}
	return "", false
}

// escHintRe is the dismissal hint a dialog's footer carries.
var escHintRe = regexp.MustCompile(`Esc to cancel`)

// flatRegion is the dialog region read as ONE line of text, top-down: each
// row trimmed, its whitespace runs collapsed to one space, the rows joined by
// a single space — so a marker Claude wrapped at a narrow width reads exactly
// as it does on one wide row. start[j] is the byte offset of top-down row j.
type flatRegion struct {
	text  string
	start []int
}

func flattenRegion(region []string) flatRegion {
	var fr flatRegion
	var b strings.Builder
	for j := len(region) - 1; j >= 0; j-- {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		fr.start = append(fr.start, b.Len())
		b.WriteString(strings.Join(strings.Fields(region[j]), " "))
	}
	fr.text = b.String()
	return fr
}

// endRow is the BOTTOM-UP region index of the row a match [start, end) ends
// on: the row holding its last byte. Every marker ends on a non-space, so a
// match never ends on a joining space.
func (fr flatRegion) endRow(m []int) int {
	last := max(m[1]-1, m[0])
	td := 0
	for j, s := range fr.start {
		if s <= last {
			td = j
		}
	}
	return len(fr.start) - 1 - td
}

// anchored checks a marker whose match ENDS on region[i] (region is
// bottom-up, so the rows BELOW that row are region[i-1], region[i-2]). The
// anchors read the region's own rows, never the flattened text: an option or
// cursor row is a row-shaped fact.
func anchored(a dialogAnchor, region []string, i int) bool {
	switch a {
	case anchorOptionBelow:
		for k := i - 1; k >= 0 && k >= i-2; k-- {
			if optionRowRe.MatchString(region[k]) {
				return true
			}
		}
	case anchorBottomRows:
		return i < 2
	case anchorCursorRow:
		for _, t := range region {
			if cursorRowRe.MatchString(t) {
				return true
			}
		}
	}
	return false
}
