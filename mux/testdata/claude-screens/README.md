# Claude Code screens (testdata for `claude_screen.go`)

Real captures only. No file here is a hand-drawn Claude screen.

## `s*.raw` + `s*.marks.json`: Claude Code 2.1.301, byte captures

Recorded 2026-10-16. Claude ran as `script -q -t 0 <raw> claude --model haiku …` inside a
headless magmux 0.15.1 pane, 100x39, on macOS. `<name>.raw` is every byte Claude wrote to
its pty. `<name>.marks.json` lists `{label, offset, cols, rows, text}`: the raw file's byte
offset at a labelled moment, plus magmux's own text capture of that moment.

A screen at a label is `raw[0:offset]` replayed through the VT parser into a 100x39
`newScrollPane` (`claudePaneAt` in `claude_screen_test.go`).
`TestClaudeCapturesReplayFaithfully` checks every replay against the mark's `text`.

| file | what it holds |
|---|---|
| `s1-box-history` | idle box with a faint placeholder; typed text wrapping mid-word; the history entry; a 9-row typed prompt in the box and in history (not abbreviated); assistant prose that begins with the prompt's words; an assistant reply quoting `❯`, `Do you want to proceed?` and `Esc to cancel`; `/clear` and `/compact` |
| `s2-permission` | the Bash permission dialog; the AskUserQuestion dialog (`❯ 1. Red` at column 0); both after Escape |
| `s3-paste` | a 4-line bracketed paste collapsed to `[Pasted text #1 +3 lines]`; a small paste NOT collapsed; a 955-byte single-line auto send collapsed to `[Pasted text #2]`; history shows both expanded |
| `s4-midturn` | a running turn (4 frames); a queued mid-turn send with its `ctrl+x ctrl+s to send now` hint and the faint `Press up to edit queued messages` placeholder (3 frames); a queued paste-mode send; after both ran |
| `s5-insert-plan` | vim on: `-- INSERT --` footer (the status line's ` I ` is the user's own); the ExitPlanMode dialog |
| `s6-markdown` | research F10: a markdown probe in the box (raw) and in history (rendered: `` ` `` `**` `*` `~~` dropped, `_` `[]()` `<b>` `\*` kept); claudish's backticked launch line in both; after it, Claude's faint (SGR 2) suggested next prompt in the box |
| `s7-bashmode` | bash mode: a `!` typed into the empty box is consumed and becomes the box's glyph (`!` + NBSP, faint `Try "…"` placeholder, footer `! for shell mode`); `! echo BASHMODE-OK` typed; the history entry `! echo BASHMODE-OK` (ordinary space) with its `⎿` output, and the `❯` box back |

Scrubbed before commit, same length so every offset still holds: the session id
(`session_01` + 22 chars → `X`s), `/Users/<name>/` → `/Users/user/` and `-Users-<name>-` →
`-Users-user-`.

## `s8-nocolor.raw` + `s8-nocolor.marks.json`: Claude Code 2.1.334 under NO_COLOR

Recorded 2026-12-02. Claude ran as `NO_COLOR=1 script -q -t 0 <raw> claude --model haiku`
inside a headless magmux 0.20.5 pane, 100x39, on macOS, with vim editing mode on (the
`-- INSERT --` footer). Same format as the `s*` files above, scrubbed the same way, plus a
`cursor` (`{x, y}`) on each mark: where Claude parked its visible cursor.

Under NO_COLOR the placeholder `Try "…"` carries NO SGR attribute: not one rune of it is
faint, so the faint filter cannot tell it from typed text. Claude parks the cursor at the
box text's first column for a placeholder, and after the text for typed text.

| mark | what it holds |
|---|---|
| `idle-placeholder` | the empty box after boot, showing the placeholder `Try "create a util logging.py that…"` |
| `typed-placeholder-shape` | the literal text `Try "refactor <filepath>"` typed into the box, cursor after it |
| `typed-placeholder-shape-cursor-home` | the same typed text with Home pressed: the one screen identical to a placeholder (same text, cursor at the first column, no attribute) |
| `cleared` | the box cleared again, the placeholder back |
| `typed` | `say only the word PONG` typed |
| `after-turn` | the turn finished, the box empty |
| `after-turn-late` | a second read of the idle screen a moment later; Claude wrote no new bytes, so its offset is `after-turn`'s |

## `s9-fakecursor.raw` + `s9-fakecursor.marks.json`: Claude Code 2.1.334, its own cursor

Recorded 2026-12-03. Claude Code 2.1.334 ran in a benchmark harness's sandboxed `HOME` (a
fresh home, no settings, no cursor flag), 120x24, on macOS, inside a headless magmux pane
whose gated send was refused on this screen. Same format as the `s8` files (with `cursor`).

Without a native cursor Claude hides the terminal's (`ESC[?25l`, never shown again) and
draws its own as an INVERSE (SGR 7) cell. Over an empty box that cell is the placeholder's
first rune: the placeholder is drawn as `ESC[7mT ESC[27m ESC[2mry …`, the `T` inverse and
not faint, the rest faint. The faint filter alone keeps the `T`. The marks' `cursor` is
magmux's cursor position and ignores the hidden state; the screen reader sees the cursor
as unknown.

| mark | what it holds |
|---|---|
| `idle-placeholder` | the empty box with the placeholder `Try "how does <filepath> work?"`, first rune inverse, rest faint, cursor hidden: the screen the send was refused on |
| `refused` | the end of the capture: the same box after the refusal |

Scrubbed before commit, same length: the sandbox temp directory's random part (`XXXX…`
under `/private/var/folders/xx/`) and a time zone.

## `s10-fakecursor-typed.raw` + `s10-fakecursor-typed.marks.json`: the fake cursor over typed text

Recorded 2026-12-03. Claude Code 2.1.334 ran locally with `CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1`
and settings `{"tui":"default","editorMode":"normal"}`, 100x39, on macOS, inside a headless
magmux pane. The fake cursor is on; the placeholder is NOT shown (hidden by usage
history), so an empty box is an inverse space. Same format as `s9`, and its `cursor`
fields ignore the hidden state the same way.

| mark | what it holds |
|---|---|
| `idle-placeholder` | the empty box after boot: an inverse space, no placeholder (the label is the scenario's name for the moment, not a description of the box) |
| `typed-placeholder-shape` | the literal text `Try "refactor <filepath>"` typed, the inverse space after it |
| `typed-placeholder-shape-cursor-home` | the same text with ctrl-a: the `T` is inverse and the rest is NOT faint, the one typed screen closest to a placeholder |
| `cleared` | the box cleared again |
| `typed` | `say only the word PONG` typed |
| `typed-cursor-inside` | the same text with the cursor moved left 4: an inverse rune inside the text |

Scrubbed before commit, same length: `-Users-<name>-` → `-Users-user-`.

## `s11-overflow-fullscreen` and `s12-overflow-inline`: Claude Code 2.1.329, a box taller than its space

Recorded 2026-12-10. Claude ran as `script -q -t 0 <raw> claude` inside a headless magmux
0.20.7 pane, 120 columns, on macOS, in a throwaway `HOME` with only onboarding and trust
set, not logged in. s11 ran with `CLAUDE_CODE_NO_FLICKER=1` (the fullscreen renderer), s12
with the default inline renderer. Both panes were 120x15: the session was started with
`LINES=16`, and headless magmux keeps one row for its status bar. A replay at 16 rows does
not reproduce s12 once its box overflows into scrollback. Same format as
the `s*` files above. The text was typed without Enter: a head
(`Context: our tool talks to local model servers …` / `Work in this order.`), then
numbered lines `N. Step number N: …` (`overflowText` in `inputgate_overflow_test.go`).

| mark | s11 (fullscreen) | s12 (inline) |
|---|---|---|
| `idle` | the empty box | the empty box |
| `typed-fits` | the head (3 rows) | the head (3 rows) |
| `overflow-early` | head + 8 lines: top rule `─── ↑ 8 more ───`, 3 continuation rows, no `❯` | head + 8 lines: the box fills the pane exactly, its top rule at row 0 |
| `overflow-end` | head + 30 lines: `─── ↑ 30 more ───` | head + 30 lines: the top rule and `❯` row are in scrollback, the viewport is continuation rows down to the lower rule |
| `cursor-up` | the cursor moved up: `↑ 19 more` above and `─── ↓ 11 more ───` as the lower rule | the same view (the inline box does not scroll) |

Scrubbed before commit, same length: the temp directory's user folder part and the random
`mm-rec-` suffix.

## `s13-overflow-agent` and `s14-overflow-agent-narrow`: Claude Code 2.1.358, a scrolled box whose top rule carries a name

Recorded 2026-12-30. Claude ran inside a headless magmux 0.20.8 pane, on macOS, with
`CLAUDE_CODE_NO_FLICKER=1` (the fullscreen renderer), in a throwaway `HOME` with only
onboarding and trust set, not logged in. s13 ran as
`script -q -t 0 <raw> claude --agent Explore` in a 120x15 pane, s14 as
`script -q -t 0 <raw> claude --agents '{...}' --agent plugin-group:very-long-agent-name-for-review`
in a 40x15 pane (both started with `LINES=16`, as s11 and s12). Same format as the `s*`
files above. The text was typed without Enter: s13 the same text as s11, then 24 Up keys;
s14 the eight lines `one` … `eight`, then 6 Up keys.

With an agent, or a session name (`-n`), Claude writes that name into the box's TOP rule,
scrolled or not, closed by one dash. In a narrow pane no dash is left between
`↑ N more` and the name, and the name is truncated with `…`. The LOWER rule never carries
the name.

| mark | s13 (120 columns) | s14 (40 columns) |
|---|---|---|
| `idle` | the empty box, top rule `───…─── Explore ─` | the empty box, top rule ` plugin-group:very-long-agent-name-fo… ─` |
| `typed-fits` | the head (3 rows), the same top rule | |
| `overflow-early` | head + 8 lines: `─── ↑ 8 more ───…─── Explore ─`, 3 continuation rows, no `❯` | |
| `overflow-end` | head + 30 lines: `─── ↑ 30 more ───…─── Explore ─` | |
| `overflow` | | the eight lines: `─── ↑ 5 more  plugin-group:very-long-… ─` over `six`, `seven`, `eight` |
| `cursor-up` | the cursor moved up: `↑ 7 more` with the name above, `─── ↓ 23 more ───` without it below | the cursor back in the first rows: `❯ one`, `two`, `three`, the unscrolled top rule, and `─── ↓ 5 more ───` below |

In s14 `idle` and `cursor-up` the UNSCROLLED top rule has no leading dash at all (it starts
with a space, then the name), so magmux finds no box there.

Scrubbed before commit, same length: the temp directory's user folder part and the random
`mm-rec-` suffix.

Derived frames (offsets with no mark, named in `claude_screen_test.go`): Claude ends every
frame with `ESC[?25h`, so a prefix ending there is a complete frame.
`TestDerivedFramesAreFrameEnds` pins each offset.

- `s4-midturn` 12771 and 12825: the background `Bash(…)` row with its running `⏺` blinked
  off, then on.

## `claudish-2.1.290-dialog-*.json`: boot dialogs, text captures

No trust dialog could be captured for 2.1.301, because every scratch directory was already
trusted. These three files are claudish's own live captures of Claude Code 2.1.290
(`claudish/packages/cli/src/pane/test-fixtures/screens/`), copied unchanged: trust, bypass
and onboarding. They hold text only, so every rune reads as non-faint.

## `size-*.json`: small-width dialogs, text captures

MTL-140 live captures taken by claudish: Claude Code 2.1.304 in a headless magmux 0.18.0
pane started with `--no-status`, its size set through `COLUMNS`/`LINES`. The capture script
is claudish's `ai-docs/sessions/mtl140-40col-20261021/capture.ts`. Each file holds `cols`,
`rows`, `lines`, `spans` and `gate`: the live magmux 0.18.0 gate reading at the moment of
capture.

| file | what it holds |
|---|---|
| `size-40x24-ask-user-question` | the AskUserQuestion dialog at 40 columns; its footer wraps as `Enter to select · ↑/↓ to navigate · Esc` over `to cancel` |
| `size-40x24-permission-bash` | the Bash permission dialog at 40 columns |
| `size-40x24-permission-write-long-path` | the Write permission dialog for a long path at 40 columns |
| `size-40x24-repl-boot-empty` | the idle, empty box after boot at 40 columns (no dialog) |
| `size-80x24-dialog-trust` | the trust dialog at 80x24, from Claude Code 2.1.299 ("resize H1 live capture"); `gate` is null |

Copied unchanged from `claudish/packages/cli/src/pane/test-fixtures/screens/`. They hold
text only, so every rune reads as non-faint. No 40-column trust capture exists;
`TestTrustDialogAt40Columns` derives one from `size-80x24-dialog-trust` by a deterministic
re-wrap in the test, and no derived screen is stored here.

## `research-2.1.301-midturn.txt`: text capture (research F9)

magmux text captures of a mid-turn send, one `=== title` block per screen, each row
prefixed with `|`. Blank rows were dropped when it was recorded. Its first screen has the
blinked-off tool row directly under the `❯` entry, which the r3 H3 rule exists for.
