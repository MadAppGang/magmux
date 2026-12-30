# Changelog

All notable changes to magmux are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Releases before v0.11.0 predate this file; their notes were generated from
commit subjects and remain on the
[GitHub releases page](https://github.com/MadAppGang/magmux/releases).

## [Unreleased]

The fix below is in the `claudestate` library and needs its next version,
v0.1.3. magmux still pins v0.1.2, so tag the library and raise the pin before
the release.

### Fixed

- **On macOS, an old answer about a link no longer holds up the watcher.** This
  concerns `magmux agents` and a magmux started with `MAGMUX_AGENTS=1`. magmux
  looks again at links that lead nowhere, beside the watcher. If a folder was
  replaced and watched again while such a look was running, the answer for the
  old folder was used for the new one, and the watcher followed a link that
  nobody had checked. If the disk behind that link did not answer, changes to
  all other files went unseen until it did. An answer now counts only for the
  folder watch that asked for it.

## [0.20.11] - 2026-12-31

### Fixed

- **On macOS, a watched link whose target was out of reach for a while is
  watched again.** This concerns `magmux agents` and a magmux started with
  `MAGMUX_AGENTS=1`, where a session file is a symlink. When magmux listed the
  link's folder while the target could not be reached, for example because a
  folder on the way to it was renamed or lost its search permission, it
  stopped watching the file. Once the target was back, its changes went
  unseen until a name in the link's own folder changed. Two of these cases
  were new in 0.20.10. magmux now keeps the file open while it still has a
  name, and looks again at every link that leads nowhere at each update. That
  look runs beside the watcher, so a disk that does not answer does not hold
  up the other files. One limit remains: when a different file takes the
  target's place, or a link had no target from the start, magmux watches it
  from the next update on, not from that moment.
- **On macOS, one file that cannot be looked at no longer costs its whole
  folder.** magmux refused to watch a folder when the lookup of one entry in
  it failed. On macOS 26 that can happen when a symlink is replaced at the
  moment magmux follows it. The folder is now watched, and the entry is looked
  at again at the next update and reported if it still fails.

### Changed

- `claudestate` is now v0.1.2. For code that uses the library: on macOS `Arm`
  now counts a folder as watched when only some of its entries failed. Those
  entries are named in `Failed` of the next `Verify`, not in that of `Arm`.

## [0.20.10] - 2026-12-31

### Fixed

- **On macOS, watching Claude Code's session files no longer leaks file
  descriptors, and can no longer hang magmux.** This concerns `magmux agents`
  and a magmux started with `MAGMUX_AGENTS=1`. fsnotify's macOS backend used
  the same descriptors from two goroutines. Stopping the watcher left every
  watched file open. Removing a watch while a file was being created could
  block for ever, and the process then could not exit. On GitHub's macOS
  runners that happened in 6 of 6 jobs, within 1,265 removals. magmux now has
  its own macOS backend, in which one goroutine owns every descriptor: about
  545,000 removals in the same test left nothing open and did not hang. Linux
  is unchanged and stays on fsnotify.
- **A folder that could not be read in full is no longer watched in part
  without a word.** When a listing fails on macOS, for example because no
  descriptors are left, magmux reports it as a problem and lists the folder
  again at the next update.

### Changed

- `claudestate` is now v0.1.1.

## [0.20.9] - 2026-12-30

### Fixed

- **A multi-line prompt that outgrows Claude Code's input box is now
  delivered when the session runs an agent or has a name.** With `--agent`
  or a session name (`-n`), Claude Code writes that name into the top rule
  of its input box. Once the box scrolled in the fullscreen renderer, the
  rule read `─── ↑ N more ───…─── Explore ─`. magmux accepted only
  dashes after the label, saw no box, and the send was refused with
  `busy`/`no_input_box`. magmux now reads that rule with or without a name,
  so the whole prompt is typed, verified and submitted as in a session
  without one. Recorded on Claude Code 2.1.358. Two limits remain, both in
  narrow panes:
  - Where the name leaves too few dashes in the rule, magmux finds no box
    even before it scrolls, so a send there is still refused. Measured at 40
    and 60 columns with a 44-character agent name, and at 24 columns with
    `Explore`.
  - With a name in double-width characters (CJK), a box that scrolls is still
    not found, so a long prompt stops partway. Seen on drawn rows up to 70
    columns, not on a real session.

## [0.20.8] - 2026-12-10

### Fixed

- **A gated typed send whose text outgrows Claude Code's input box now types
  every write.** Once the text was taller than the space Claude gives the
  box, its `❯` row left the screen, magmux saw no box at all, and the send
  stopped partway with `no_input_box` (`typingStopped: deadline`) while
  Claude was drawing every byte. Both renderers are handled. Under
  `CLAUDE_CODE_NO_FLICKER=1` the box scrolls inside a fixed window under a
  `─── ↑ N more ───` rule: magmux reads that window and verifies a send when
  the window is the end of what was typed, reported as the new
  `verified:"scrolled_tail"`. Text hidden above the window cannot be
  compared, so the window is held to more than its end. A scrolled box is
  never empty, so a send that needs an empty box is refused
  `box_not_empty`. A box scrolled so that rows are hidden below it
  (`↓ N more`) is never verified, by any send. A window that would look the
  same with part of the last write missing, because the text repeats, is
  waited for; if it still repeats at the deadline, typing stops or Enter is
  withheld, and the reply says so. Keys after typed text wait until the
  whole text is drawn. After a scrolled verify, Enter is never re-sent.
  Acceptance needs the whole prompt, in history or the transcript, never a
  long prefix of it. Under the default renderer the box grows past the
  pane: magmux reads its top back out of the pane's scrollback and compares
  the whole box exactly, as before. Recorded on Claude Code 2.1.329 and
  checked on 2.1.341.

## [0.20.7] - 2026-12-03

### Fixed

- **A gated send to Claude Code drawing its own cursor no longer waits
  forever on an empty input box.** Unless it is told to use the terminal's
  cursor, Claude Code 2.1.334 hides it and draws its own as an inverse cell.
  Over an empty box that cell is the placeholder's first rune, so the
  placeholder is drawn as one inverse letter followed by faint text. magmux
  dropped the faint part and kept the letter, read the box as holding `T`,
  and every send answered `busy`/`box_not_empty`. A fresh `HOME` with no
  settings is enough to hit it. magmux now records the inverse attribute
  beside the faint one and reads a one-row box whose first rune is inverse
  and whose other visible runes are all faint as the empty placeholder. Typed
  text is unaffected wherever the cursor sits: after the text, at its start,
  or inside it. The one exception is a single typed character with the cursor
  on it and faint text drawn after it; that box reads as empty, and the
  pre-Enter check then withholds Enter, so nothing is submitted.

## [0.20.6] - 2026-12-02

### Fixed

- **A gated send to Claude Code running under `NO_COLOR` no longer waits
  forever on an empty input box.** Claude Code 2.1.334 under `NO_COLOR`,
  `FORCE_COLOR=0` or `CI=true` draws its `Try "…"` placeholder with no faint attribute,
  so magmux read the placeholder as typed text and every send answered
  `busy`/`box_not_empty`. magmux now also recognises the placeholder by where
  Claude parks its cursor (at the start of the box text) together with the
  placeholder's exact shape, in a one-row box. Typed text of exactly that
  shape with the cursor moved to its start reads as empty; a send into it
  then withholds Enter and answers `text_mismatch`, so nothing is submitted.
- **The final check before Enter waits for a reader that has not drawn the
  last write yet.** When Claude Code took every earlier chunk of a typed send
  and stalled on the last one, the box held the start of the text, and the
  check concluded `text_mismatch` one second after the box stopped changing.
  Between chunks the same box was already waited for. The final check now
  waits for it too, to the readiness deadline (`readyTimeoutMs`). A box still
  behind at the deadline answers `text_mismatch` with no Enter and nothing
  retyped, and the detail says the box held the start of the text and Claude
  Code had not drawn the rest. The wait is skipped when typing stopped early
  or the terminal reset its stdin after the first byte; the reply then names
  the reset. `SendBudget` is unchanged.
- **A window resized while magmux was still starting up is no longer
  missed.** magmux asked for SIGWINCH only after the socket was open, so a
  client could read the boot size and the window could change before the
  signal was watched for. That signal was ignored and the size never
  updated. magmux now subscribes before the socket opens, and the first
  resize after startup is applied with the window's current size.

## [0.20.5] - 2026-11-28

### Fixed

- **A blank stretch of a gated typed send no longer goes out on no
  evidence.** The box check before each chunk compares without whitespace,
  so a chunk that was only spaces, or a typed newline, already "matched"
  before Claude Code had read it, and the next chunk followed at once. A long
  run of blank lines or a deep indent could again queue more than 800
  unread characters, which Claude Code takes as a paste. A gated typed send
  now cuts its writes so each one ends with a visible character: whitespace
  travels with the next write that holds one, and whitespace at the end of
  the text goes in the last write. A box showing that character is evidence
  that the whole write was read. A typed text whose blank run would make one
  write longer than 800 characters is refused `bad_request` before anything
  is written (send it as paste or auto instead). Ungated typed sends write
  exactly as before. A gated typed send with blank runs reports fewer
  `writesTotal` than before.

## [0.20.4] - 2026-11-28

### Fixed

- **A gated typed send writes each chunk only once the input box shows what
  was written before it.** The check before every chunk after the first was
  a readiness check, and readiness never compares the box with the text: a
  Claude Code that reads its input late still shows the earlier box, in raw
  mode, with nothing changing, so readiness said ready and magmux kept
  writing while nothing was being read. Claude Code then took more than 800
  characters in one read and recorded the prompt as pasted content instead
  of typed text. Now each chunk after the first waits until the box holds
  exactly the text written so far, reading the box every 10 ms, to the send's
  readiness deadline but never less than 1.2 s per chunk
  (`SendTypedChunkMin`), so a reader slow on every chunk is not cut off
  partway through a long prompt. The 8 ms timed gap between chunks is gone
  from gated sends whose box content is known. A box that holds only the start
  of what was written, an empty box included, is waited for rather than given
  up after 1 s. The
  stop reasons are unchanged, and nothing is ever retyped or cleared. One
  visible consequence: a typed send whose box never shows its first chunk
  stops after one write (`typingStopped`), where it used to write the whole
  text into a box nobody was reading. Ungated typed sends, pastes and key
  sends write the same bytes as before. `protocol.SendBudget` counts one box
  read per typed write (`SendTypedVerifyStep`).

### Added

- **`expectBox` on `send`: gated typing into a box that already holds
  something.** A gated send refused any box with text in it
  (`busy`/`box_not_empty`), so nothing could type after a pasted image.
  `"expectBox":"[Image #1]"` names what the box must hold: the send types
  only into a box holding exactly that (anything else, an empty box
  included, is waited for and then refused `busy`/`box_not_empty`, with
  nothing written), and every check after it expects `expectBox` plus the
  text written so far, the final verify included. It is refused
  `bad_request` on a send that is not gated. The Go client has
  `SendOptions.ExpectBox`.
- **`capabilities: typed-verify expect-box` in `magmux --help`**, so a
  driver can refuse an older magmux that lacks either.

## [0.20.3] - 2026-11-23

### Fixed

- **A gated typed send no longer stops typing partway on one not-ready
  frame.** A typed text is written in 32-rune chunks with a readiness check
  before every chunk after the first, and any not-ready answer there that was
  not a dialog — one frame without an input box was enough — ended the typing
  for good. The rest of the text was never written, and the reply was the
  ordinary `text_mismatch` ("the box holds 64 of 100 non-space runes"), with
  nothing saying that magmux itself had stopped. The delivery now keeps the
  pane's typing token and waits, to the same readiness deadline, until the box
  holds exactly what was written so far, then types the rest. It never
  retypes and never clears. It stops for good only on a dialog, a terminal
  reset since the first byte, a box that holds something else for 1 s, the
  deadline, shutdown, a dead pane, or (between keys) a box whose content an
  editing key made unknowable; a stopped send never presses Enter, even when
  the unwritten rest is blank, and its error says "typing stopped after W of
  T writes (reason)".

### Added

- **`writes`, `writesTotal` and `typingStopped` on gated send replies.** Every
  reply of a gated send that wrote anything states how many text chunks and
  keys reached the pane (`writes`) of how many it would make (`writesTotal`);
  an ok reply always has the two equal. A failure whose typing stopped short
  also carries `typingStopped`: `dialog`, `terminal_reset`, `box_changed`,
  `deadline`, `cancelled`, `pane_dead` or `not_ready`. They ride on every
  transport beside `boxEmpty` (socket, HTTP, SSE, WebSocket, Firebase, plugin
  replies), and Go callers read them with `protocol.TypingOf`.

## [0.20.2] - 2026-11-22

### Fixed

- **A gated send no longer types a second copy of its text.** When Claude
  Code's input box stayed empty after typing, magmux cleared it with ctrl-u
  keys and typed the text again (`never_drawn`, `terminal_reset`). An empty
  box does not prove Claude Code read the text: a Claude Code that has drawn
  its box and stopped reading its input leaves the first copy unread in the
  terminal, and a ctrl-u is no cancel for unread bytes — Claude Code ignores
  it inside a read of about 64 bytes or more, and drops it during early-input
  capture while keeping the printable bytes. So the clear did nothing and the
  two copies landed joined when Claude resumed. Neither signal proves a loss:
  a terminal reset does not flush the input queue, and a 3 s blank is not a
  drop. A send whose box stays empty now types the text once, writes no
  ctrl-u and presses no Enter, and answers `not_accepted` `text_mismatch`
  with a detail saying the box stayed empty — never drawn, or after a
  terminal reset — and that the text was not retyped. Whether to send again
  is the caller's decision. The optional reply keys `retyped` and
  `retypeCause` no longer appear. `protocol.SendRetypeClearMax` is
  deprecated (nothing writes a clear); `protocol.SendBudget` is unchanged,
  its retype terms kept as headroom.

### Added

- **`boxEmpty` on every gated `text_mismatch`.** The reply states
  `"boxEmpty":true` when the final verify read the input box empty after the
  send typed, and `false` when the box held text, beside `maybeSubmitted` on
  the socket, HTTP, the WebSocket, SSE error events, Firebase command results
  and plugin replies. `protocol.Error.BoxEmpty` and `protocol.BoxEmptyOf`
  read it; the Go client carries it through.

## [0.20.1] - 2026-11-21

### Fixed

- **A retyped send no longer submits its prompt twice.** When a gated `send`
  saw Claude Code's input box stay empty after typing (`never_drawn`,
  `terminal_reset`), it typed the text once more straight after the first
  copy. An empty screen does not prove an empty input buffer: under load
  Claude Code reads typed bytes well before it draws them, so both copies
  reached the box and one Enter submitted them together. Every retype is now
  preceded by paced ctrl-u keys that clear whatever part of the first copy
  the box holds, counted at the narrowest box magmux admits so no resize can
  leave it short. A send the clear cannot cover — a pane under 14 columns, a
  text needing more than `protocol.SendRetypeClearMax` (104) keys, a
  multi-line text, or one starting with `!` — is answered `text_mismatch`
  and not retyped, and the Enter is withheld if the box held more than was
  typed after a retype. `protocol.SendBudget` counts the clear once. Reply
  fields and reason strings are unchanged, and a send that needs no retype
  gains no bytes and no latency.

## [0.20.0] - 2026-11-14

### Added

- **`claudestate`, the Claude Code observation library**, as a nested module
  of this repository (`github.com/MadAppGang/magmux/claudestate`). It owns the
  contract — every decoder of Claude Code's files under the Claude root — and
  the runtime: the filesystem watch, one actor per session, and the hub.
  magmux's session observation (`magmux agents`, the socket `agents` verb, MCP
  `list_agents`, the panel's attention view) now runs on it; magmux keeps its
  panes, its wire, its actions, its policy, its audit trail and its
  notifications. The root requires it by version, never by `replace`.
- **Background jobs** (D6). `magmux agents` reads `~/.claude/jobs/` and
  publishes Claude Code's background sessions. A job's process and its job
  record are ONE row, keyed by the job; `--json` rows for jobs carry a new
  `job` member (`omitempty`, on job rows only). A job no process claims has
  `pid: 0`. A `blocked` job is `waiting`, needs a human, and is ANNOUNCED by
  notifications like a waiting session; a `working` job is `busy`. A `done` or
  `failed` job is `status: null` with the job's word in `statusRaw` and
  `confidence: authoritative` — a pair no earlier row had.
- **`--jobs DIR`** for `magmux agents` and `magmux agents focus`. With no tree
  flag the whole Claude root is read; with `--root` and no `--jobs`, the jobs
  source is off, so a staged registry never reads the real jobs tree. A focus
  target found nowhere while jobs were off says so.

### Changed

- **The control panel is on-box only for the life of a magmux started with
  `MAGMUX_AGENTS=1`** (X5): every pane read of it — `watch`, `watch_all`,
  `capture`, `transcript` — is refused with `panel_private` to a caller not on
  the local socket.
- **Wire changes** of the `agents` document, each against goldens recorded by
  the previous code and cited by decision row in `obsview/wirechanges.go`:
  - D2: `color` is the last `type:"agent-color"` record's `agentColor` and
    nothing else. A transcript that carries `agentColor` only on other
    records now has `color: null`.
  - D5: one session id whose transcript is in two project directories is
    ambiguous and is never opened: `subagentCount`, `color` and
    `fault.apiErrors` are `null` for it.
  - D6: job rows and the `job` member (above). A `kind:"bg"` session's row is
    the job's row, keyed by its job, even before the job record appears.
  - D11: a job record with no session id is a row of its own (`"id": ""`,
    `pid: 0`, no `job` member) rather than dropped, and the problem is
    reported.
  - D12: two `kind:"bg"` processes claiming one job are ONE row (the live
    one speaks); two registry files naming one session id and one pid are one
    row; a second interactive process on a session id is its own row and is
    now fully enriched (it had no confidence or verdict before).
- **`magmux agents focus` refuses an ambiguous session id** (D12): an exact id
  that names two sessions — two processes, or a job and its resume — is
  refused with every pid and job listed, where it used to focus the first. A
  pid reaches a job through any process that claims it; pid 0 is refused.
- The Claude pane controller reads Claude's registry through the library: a
  registry file whose whole body is JSON `null` is now "not found", where it
  was a found, empty entry. A declared transcript path that names a directory
  no longer binds.
- `mux/claude_e2e_test.go` (the real-Claude end-to-end test) compiles only
  under the `claude_e2e` build tag: `MAGMUX_CLAUDE_E2E=1 go test -tags
  claude_e2e -run TestClaudeE2E -count=1 -timeout 30m -v ./mux/`. No CI job
  passes the tag.
- The read-only view socket (`--view-sock`) is off-box for session
  observation: it refuses the `agents` verb `forbidden`/`read_only`, and in a
  magmux started with `MAGMUX_AGENTS=1` it refuses every read of the control
  panel (`capture`, `transcript`, `watch`, `watch_all`) `panel_private`, as an
  off-box caller is refused. A viewer sees one magmux, never every Claude Code
  session on the machine.
- magmux now depends on claudestate v0.1.0, a tagged module.

### Fixed

- A Claude registry or job record with bytes after its JSON object (the tail
  an in-place rewrite that shrank it leaves behind) is torn, and retried,
  rather than read as a whole record.

## [0.19.0] - 2026-11-09

### Added

- **`--view-sock`: a read-only unix socket.** magmux also binds
  `magmux-<id>.view` beside the control socket. A client on it gets what a
  `--listen` view token gets: the event stream, `capabilities`, `list`, `ops`,
  `capture`, `transcript`, `watch` / `unwatch` / `resync`, and `--view-op`
  grants. Everything else (`send`, `input`, `resize`, `open_pane`,
  `close_pane`, `focus`, `status`, `tint`, `overlay`, `pilot`, `agent`, plugin
  registration) is refused with code `forbidden`, reason `read_only`. The gate
  is the view token's rule (`auth.Store`), checked on the socket before any
  verb runs. `capabilities` now reports `readOnly` and, when the flag is set,
  `viewSocket`. The flag is optional and the control socket is unchanged. A
  view socket that cannot be bound stops magmux at startup. The startup sweep
  removes a dead pid's stale `magmux-<pid>.view`. The name does not end in
  `.sock`, so tools that discover sessions by `magmux-*.sock` do not see it.

## [0.18.1] - 2026-10-21

### Fixed

- **Dialog detection at 40 columns.** At 40 columns Claude Code wraps the
  AskUserQuestion footer to `… · Esc` / `to cancel`, so the gate named
  `dialog:question` but did not mark it `dismissable`. A send with
  `dismissDialogs:true` then pressed no Escape. The dialog region is now matched
  as one flattened line, so a wrapped hint or marker is still found. The trust
  and API-key boot markers are longer than a 40-column row and could not be
  named there before. The region still stops at the first rule row, so
  conversation history above it is never read as a dialog.

## [0.18.0] - 2026-10-20

### Added

- **Deep socket directories.** `--sock-dir` and `MAGMUX_SOCK_DIR` are honoured
  at any depth: magmux binds, and `magmux mcp` and the Go `client` package
  dial, a socket whose path is longer than the OS's address limit (104 bytes
  on macOS, 108 on Linux). On macOS the socket is addressed by its name from a
  per-thread working directory, on a thread used for that one call and then
  discarded; on Linux through `/proc/self/fd`. No process-wide working
  directory changes, so panes, plugins and concurrent dials never see it.
  The new leaf package `unixsock` does both, for any program that imports
  `client`.

### Changed

- **BREAKING: an unusable `--sock-dir` or `MAGMUX_SOCK_DIR` is fatal.** A
  directory that is missing, is not a directory or is not writable makes
  magmux exit 1 with `magmux: --sock-dir "DIR": REASON` (or
  `MAGMUX_SOCK_DIR "DIR"`) on stderr, and `magmux mcp` exit 1 with the same
  reason on stderr and nothing on stdout. Neither falls back to `/tmp`: a
  caller polling the directory it asked for now gets an exit status instead
  of a socket somewhere else. A given `--sock-dir` is the whole answer, so a
  stale `MAGMUX_SOCK_DIR` cannot veto a correct flag.
- **BREAKING: a socket that cannot be bound exits 1.** magmux binds before it
  starts any pane or plugin, and a failed bind prints
  `magmux: socket PATH: ERROR` and exits 1 instead of running with no socket.

## [0.17.0] - 2026-10-20

### Added

- **A Claude pane can be told which session it runs.** `--session-id ID` and
  `--transcript PATH` (with `--controller claude-code` and exactly one `-e`),
  or `session_id` / `transcript` beside `"controller":"claude-code"` in
  `open_pane`. The pane then tails exactly that transcript, waits for it to
  appear, and never guesses one; Claude's session registry is read by that id.
  An id alone is looked up under `CLAUDE_CONFIG_DIR` (else `~/.claude`).
- **`list` and `results` say which transcript a Claude pane reads**:
  `sessionId`, `transcriptPath`, `bound` (`named`, `prompt` or `mtime`) and
  `transcriptSeen`, so a caller can check the binding before trusting the gate.
- **`"maybeSubmitted":true` on a `not_accepted` reply** whose text may already
  be in the conversation through an Enter that was not magmux's (the box
  showed the text and emptied, or the conversation moved while it stayed
  empty). Such a reply must never be answered by sending again; until now it
  could only be recognised by its wording. Carried on the socket, HTTP,
  WebSocket, SSE, Firebase and plugin replies, and by the Go client
  (`protocol.MaybeSubmittedOf`).

### Fixed

- **A declared wrapper pane no longer reads another session's transcript.**
  With no prompt to match, discovery took the newest transcript in the cwd's
  project directory, and a wrapper's child writes none until its first prompt
  is accepted — so a sibling slot or the parent session in the same directory
  won, and the claim stuck. The gate then answered from that session: a false
  `busy dialog:permission` from its registry, refused retypes from its
  conversation. Declaring the session (above) is the fix; an undeclared pane
  still guesses, and now says so with `bound:"mtime"`.
- **Transcript discovery honours `CLAUDE_CONFIG_DIR`**, as the registry lookup
  already did, instead of always looking under `~/.claude/projects`.
- **The status bar's `r auto` hint appears and disappears at once** when a
  `resize` enters manual mode at the current size, or `{"auto":true}` leaves it
  without a size change. It used to wait for the next unrelated output.

## [0.16.0] - 2026-10-17

### Added

- **A `send` into a Claude Code pane waits until Claude can take it, and says
  whether it did.** Such a pane is *gated*: `list` and `results` show it as
  `gateBasis` (`direct` for a `claude …` launch, `declared` for
  `--controller`). A gated send types nothing until the input box is on screen,
  the terminal has been raw and still for a second, no dialog is showing, the
  box is empty and vim mode is off. It presses Enter only once the box holds
  exactly what was typed, and it answers ok only when evidence attributable to
  THAT send appears: a NEW user-prompt entry carrying the text after the
  prompt entries the verify saw (placed by those entries alone, never by
  assistant or tool output, which streams and repeats), or a transcript record
  of it SUBMITTED after the verify — a queued prompt counts from its
  `queue-operation` enqueue, and an older identical queued prompt that runs
  later is still the older one. An identical older prompt scrolling back into
  view, or read late from the transcript, is not evidence; where the screen
  cannot say which entries are new (only identical prompts visible and the top
  of the conversation off screen, or a screen-wiping `/clear`) the history
  gives none, and without the transcript the reply is `unconfirmed`. The
  pre-Enter verify waits for Claude to draw the text (it re-reads the box
  until it matches or has stopped changing for a second, for at most 3 s, and
  never less than 1.2 s whatever `readyTimeoutMs` leaves), because Claude can
  take several hundred milliseconds to draw typed text. If the box never
  showed any of the text and no other Enter submitted it meanwhile, it is
  typed ONCE more within the same deadline on either signal of loss: the box
  stayed completely empty for that second AND the terminal reset after the
  text was typed (`retypeCause:"terminal_reset"`), or the box was completely
  empty on every read for the whole 3 s window, with no reset — Claude
  dropped the text silently (`retypeCause:"never_drawn"`), provided the
  conversation above the box did not change and no turn started meanwhile —
  otherwise somebody else's Enter may have submitted it before it was drawn,
  and the reply is `text_mismatch` saying so. The ok reply then
  carries `retyped:true` and `retypeCause`. A box that held part of the text,
  all of it, or more than was typed is never retyped, and nor is a paste (a
  late-drawn paste plus its retype would be two `[Pasted text]` tokens, and
  two new tokens are now a mismatch on every verify). A box that showed the
  text and then emptied without magmux's Enter is `text_mismatch` saying it
  is unknown whether another Enter submitted it, never "nothing was
  submitted" — and that includes a box whose text was drawn and then wiped by
  a startup reset, which is therefore not retyped either. The ok reply adds
  `waitedMs` (including any return to the gate),
  `verified` (`exact`, `paste_token` or `non_empty`), `accept` (`confirmed`,
  `resent_enter`, `in_box` for a send with no Enter, or `submitted_by_other`
  when somebody else's Enter submitted the text — `enter` is then false,
  because on a gated reply `enter` says whether magmux pressed it) and
  `evidence`
  (`history` or `transcript`). Typing while Claude is working is allowed:
  Claude queues it, and the queued entry is the evidence. A pane is `direct`
  unless it is print mode, `--version`/`--help`, or a subcommand as the FIRST
  argument: `claude --name doctor` is an interactive session and is gated, and
  so, conservatively, is `claude --settings x mcp list`. Sends to every other
  pane are byte-identical to before, reply included.
- **`--controller claude-code` declares every `-e` and `-g` pane a Claude Code
  pane, whatever command starts it.** This is how a wrapper that runs `claude`
  itself, such as claudish, gets the gate. `open_pane` takes
  `"controller":"claude-code"` for the same thing, one pane at a time. A grid
  that mixes shells with Claude panes should declare per pane, because the flag
  gates the shells as well.
- **`busy` carries a `reason`, and a new code, `not_accepted`, says the box did
  not take what was typed.** The busy reasons are `starting`,
  `terminal_not_ready`, `no_input_box`, `box_not_empty`, `vim_mode`,
  `dialog:<kind>` (permission, question, plan, select, trust, bypass, api_key,
  onboarding) and `typing_in_progress`. The hub's own `busy` errors now carry
  `queue_full` or `in_flight`. The not_accepted reasons are `text_mismatch`
  and `empty_box` (Enter was not pressed) and `still_in_box` and `unconfirmed`
  (it was). `"typed":true` on an error means bytes had reached the pane before
  it failed. `not_accepted` is HTTP 409, and every transport carries `reason`
  and `typed` beside `code`.
- **`send` takes `dismissDialogs`, `readyTimeoutMs` and `noGate`.**
  `dismissDialogs` presses Escape on a permission, question or plan dialog
  before typing and again before the Enter. Escape declines, and nothing is
  ever approved. A `select` dialog (the catch-all for the generic
  `Enter to confirm · Esc to cancel` footer, which boot dialogs share) and the
  boot dialogs themselves are never Escaped: Escape on the trust prompt exits
  Claude. `readyTimeoutMs` is the readiness deadline (default 10000,
  at most 60000). `noGate` gives the ungated behaviour on a gated pane, dialog
  included. The MCP `send_keys` and `send_and_wait` tools take them as
  `dismiss_dialogs`, `ready_timeout_ms` and `no_gate`.
- **`list` and `results` show the gate's view of a gated pane:** `input`
  (`ready`, `reason`, `detail`, refreshed four times a second, advisory),
  `gateBasis`, and `editorOverride` (below).
- **Go: `client.Session.SendWith` and `client.SendOptions`**, which wait as
  long as the send can take; `protocol.ReasonOf`, `protocol.TypedOf`,
  `protocol.SendBudget`, and the `protocol.Reason*` constants.

### Changed

- **Claude panes that magmux launches directly run in normal editor mode,
  interactive ones included.** Under vim mode the box starts in INSERT and a
  stray keystroke is a command, so magmux adds `--settings='{"editorMode":"normal"}'`
  to a direct `claude` launch, or merges `editorMode` into the caller's own
  `--settings` and keeps every other key. A settings FILE is merged into a
  private copy (`{sock-dir}/magmux-settings-<euid>/`, mode 0600), which is
  removed when the child is reaped. `editorOverride` reports `added`, `merged`,
  `merged_file`, `unparsed` (a rewrite that was not provably safe, so the
  command runs unchanged) or `delegated` (a declared wrapper must do it
  itself). The `cmd` that `list` and `results` report is the rewritten one. If
  `-- INSERT --` shows anyway, every gated send is refused `busy`/`vim_mode`.
- **On a gated pane, the default `enter` no longer reaches a dialog.**
  `{"keys":["2"]}` submits, because `enter` defaults to true, so while a dialog
  shows it is refused `busy`/`dialog:<kind>`. Answer a menu with
  `{"keys":["2"],"enter":false}`, which is never gated, or with `noGate`.
  `enter`/`return` may only be the last key, a final Enter key plus
  `"enter":true` is two Enters, and an unknown key name is refused. All three
  are `bad_request`, before any byte is written.
- **On a gated pane a CR inside `text` is a newline.** `\r` and `\r\n` become
  `\n` in every mode, so the only Return a gated send presses is its final,
  checked Enter; any other control character but tab is `bad_request`. A text
  starting with `!` (Claude's bash mode) is verified as the mode switch plus
  the command, and confirmed by its `! command` history entry, also when a
  long command collapses to a paste token in the box. Ungated panes
  get `text` exactly as sent.
- **`claude` subcommands and `--version`/`--help` are not gated or
  rewritten.** Like `claude -p`, `claude mcp list`, `claude update`,
  `claude doctor` and the rest never show an input box, so a launch of one is
  not a direct Claude pane. Only the FIRST argument is read as a subcommand:
  after an option a word may be that option's value (`--name doctor`), so such
  a launch stays direct and gated. An unquoted `~/` `--settings` path after a
  plain `cd` is still merged, since `cd` cannot change HOME; after a command
  that could (an assignment, `export`, `eval`, `source`, …) it is left
  unparsed.
- **Go API: `protocol.Error` has four fields now (`Code`, `Msg`, `Reason`,
  `Typed`).** Additive, but a composite literal written WITHOUT field names,
  `protocol.Error{code, msg}`, no longer compiles. Name the fields, or use
  `protocol.Errf`.
- **A caller's timeout no longer cuts a send short.** REST, Firebase and `call`
  used to run a send under the caller's context, so a timeout between chunks
  left half a prompt in the box. The delivery now runs until it finishes, and
  only shutdown cancels it. A caller that stops waiting gets `timeout` while the
  text and the Enter still land. When `timeoutMs` is absent, the default wait of
  `call`, REST and the WebSocket is at least the gated send's own bound: about
  21 s for a short prompt, about 71 s with `readyTimeoutMs:60000`.
- **The MCP send tools say why a send failed:**
  `could not send to pane 2: busy (dialog:permission): … (text was typed)`.
  `send_keys`'s own timeout went from 60 s to 3 minutes, so it can hold the
  longest gated send.

### Fixed

- **Prompts sent while Claude Code starts up are no longer lost or left
  unsubmitted, and claudish and agent prompts land.** Claude Code draws its box
  at about one second, then resets its terminal once or twice. Under a full
  plugin load that reset came about 2.5 s after spawn, sometimes after the box
  was already up. A prompt typed into that window vanished, or sat in the box
  unsubmitted, while `send` answered ok because the bytes had reached the PTY.
  claudish team runs failed four slot launches in six with
  `prompt_not_accepted`. In normal mode a second Enter rescued the stuck box.
  In vim mode it did not, which made the loss unrecoverable. The gate waits
  the reset out, the box check catches what it still eats, and the forced
  normal mode makes vim's failure impossible on a pane magmux launches.
- **A one-shot socket client no longer loses the instructions it sent.** A
  script that pipes its lines into `nc -U` and hangs up has closed before
  magmux writes its connect-time snapshot, so that write fails. magmux used to
  close the whole socket on that failure, and when the close came before the
  first read, the client's unread lines were thrown away and nothing was typed.
  It hit about one run in two hundred. Now the failed write shuts only
  magmux's sending side. Every line the client sent is still read and
  delivered, and the socket is closed once the reader is done with it.

## [0.15.1] - 2026-10-16

### Fixed

- **A screen that grows in rows lets relative cursor moves reach the new
  bottom.** A resize used to lower the scroll region's bottom on a shrink and
  never raise it on a grow, so after any grow (a client's `resize`, a bigger
  window, the panel hiding) CUD and CNL stopped at the old last row. Claude
  Code redraws with relative moves after `SIGWINCH`, so its input box, footer
  and status line collapsed onto that one row and its turns never settled.
  A resize now resets the margins to the full screen, on both the primary and
  the alternate screen, as xterm does; a child that wants a region sets it
  again after `SIGWINCH`.
- **`-w` delivers the final `awaiting_input` snapshot again.** When `-w`
  ended a run, the last snapshot was published and then discarded with the
  subscriber's backlog at teardown whenever its writer had not reached it, so
  the live stream could end on `starting` while `results` said the pane was
  idle (issue #2, back through the hub refactor). The quitting render's
  events now travel with the finals, ahead of `results`.

## [0.15.0] - 2026-10-15

### Added

- **`resize`: a client can set the screen's size.**
  `{"type":"resize","rows":R,"cols":C}` sizes the whole screen, and
  `{"type":"resize","pane":0,"rows":R,"cols":C}` sizes the one session pane
  directly, so a headless session can be made the size of whatever is showing
  it and every child gets a real `SIGWINCH`. The reply is
  `{"rows","cols","changed","manual"}`. The size holds until
  `{"type":"resize","auto":true}` or `Ctrl-G r`; the window changing size never
  releases it, and on an interactive terminal a smaller window clips it until
  the window grows back. The same size again answers `changed:false` and
  touches nothing — no reflow, no `SIGWINCH`, no keyframe. Refusals are
  `bad_request`, `too_small` (any session pane under 3×20), `too_large` (a side
  over 10000, more than 4,000,000 cells, or larger than an interactive
  terminal), `no_such_pane` and `pane_is_control`, and a refused resize leaves
  every pane exactly as it was. It is a `control` op, so `call`,
  `POST /v1/ops/resize` and the WebSocket reach it and a view token does not.
  Growing keeps scrollback at its old width; **shrinking discards the live
  cells that no longer fit**, so a client following a window should debounce.
  `magmux mcp` has no tool for it yet.

### Changed

- **`Ctrl-G r` is now magmux's.** It returns to the terminal's size after a
  client's `resize`, and says so in the status bar when there is nothing to
  release. It used to reach the focused pane as `^G r`; like `Ctrl-G p`, `s`
  and `[`, it is now claimed whether or not the mode it controls is on.

## [0.14.0] - 2026-10-02

### Added

- **`send` can type, and can paste.** `"typed":true` types the text the way a
  person does: short runs of characters with a pause between them, and every
  newline as a ctrl-j of its own, never bracketed. A TUI cannot tell one large
  write from a paste, and Claude Code (2.1.286) treats any read over 800
  characters as one, then hands a paste over 800 characters or 2 newlines to
  its model as `<pasted_content>` — text the user did not write. Typed, the
  same instruction is the user's own. `"paste":true` is the opposite gesture:
  the text is one bracketed paste whatever it holds, a single line or nothing
  at all, which is how a terminal delivers a dropped file path and Cmd+V over a
  clipboard image. The two are exclusive; a paste into a pane that never
  enabled bracketed paste is refused rather than typed. With neither, `send` is
  unchanged.

## [0.13.0] - 2026-09-17

### Added

- **Remote control: magmux over HTTP, WebSocket and server-sent events.**
  `--listen 127.0.0.1:7777` serves a small REST surface (`/v1/panes`,
  `/v1/ops`, `/v1/ops/{name}`, `/v1/panes/{n}/screen`, `/v1/capabilities`), an
  event stream at `/v1/events`, and a WebSocket at `/v1/ws` that carries ops,
  replies, events and — this part is new everywhere — **live pane frames**. A
  frame is a row-level diff with style runs and a cursor, so a browser can
  render a session without a terminal emulator; `mode:"notify"` sends bare
  change notices instead, for a client that would rather fetch the screen
  itself. Everything a local program could already do over the unix socket, a
  remote one can now do in the same words, because both are adapters onto one
  hub. Off unless you ask for it: without `--listen` no token is generated, no
  file is written and no port is opened.
- **A token that is always there, and never on a command line.**
  `MAGMUX_TOKEN`, `--token-file`, or magmux generates one into
  `{sock-dir}/magmux-{id}.token` at mode 0600 and removes it at exit. It is
  resolved and written *before* the listener binds, so an accepting port
  implies a finished token file — poll the port, then read the file, with no
  window in between. Comparison is constant-time over digests, and a token file
  that is a symlink, is not owned by you, or is readable by anyone else is
  refused rather than shrugged at.
- **A read-only credential.** `--view-token-file` grants `capabilities`,
  `list`, `ops`, `capture`, `transcript` and `watch`; everything that types,
  steers or decorates is 403. `--view-op plugin.op` opens one named exception
  at a time. For a dashboard on a wall or a screen-share, where the session
  should be visible without handing over the keyboard.
- **Single-use tickets**, minted by `POST /v1/tickets` and spent on the two
  endpoints a browser cannot put a header on — `/v1/events` and `/v1/ws`. Thirty
  seconds, one use, and it inherits the kind of the token that minted it, so it
  is never a way up. A WebSocket can also carry the token as the subprotocol
  `magmux.auth.<token>`, which magmux never echoes back.
- **TLS and browser controls.** `--tls-cert` / `--tls-key` for HTTPS and WSS,
  `--allow-origin` for CORS. A non-loopback bind without TLS prints a loud
  warning — the token and every keystroke would be in clear text, and a pane is
  a shell — but is not refused, because a VPN interface is a legitimate place to
  listen.
- **Plugins: `--plugin CMD`.** A plugin is a separate process that connects to
  magmux's socket and registers a name and some ops. Its ops then appear in the
  op table as `<plugin>.<op>` and *every* transport can call them — the socket's
  `call`, `POST /v1/ops/{name}`, a WebSocket, an MCP tool (`<plugin>__<op>`), a
  signed Firebase command — with no code in magmux that knows what the plugin
  does. A plugin can open a pane with `controller:"self"` and become that pane's
  controller, which is how something other than Claude Code can report a
  session's state. `examples/plugins/ticket-runner` is a complete worked
  example in TypeScript with no model, no network and no API key; `sdk.ts` and
  `client/pluginsdk.go` are the client libraries.
- **MCP: panes as resources, plugin ops as tools.** `magmux mcp` now publishes
  `magmux://{session}/pane/{n}/screen` and
  `magmux://{session}/plugin/{name}/events` as readable, subscribable
  resources — `resources/subscribe` yields `notifications/resources/updated`
  when a pane moves, whoever moved it — and turns every plugin op into a tool,
  announced with `notifications/tools/list_changed` when a plugin registers or
  dies.
- **A Firebase Realtime Database mirror: `--firebase config.json`.** Pane state,
  the op catalogue, an event ring and the screens at 2 fps, so a phone on a
  train can watch a build finish. Optionally the other direction too: a client
  can write a command back, defended twice over — the shipped security rules
  refuse a non-owner uid, and magmux verifies an HMAC with a key that is never
  in the database. A command runs at most once, because magmux writes a durable
  claim and waits for it to be acknowledged before any side effect.
  `examples/firebase/` has the rules, a config template, an emulator setup and
  the committed HMAC vector any signing client must reproduce.
- **`test/rc/*.ts`: six end-to-end validation cases** against a real binary over
  HTTP, WebSocket, SSE, the unix socket, `magmux mcp` on stdio and a Firebase
  emulator. Unlike `test/ui/*` they cost nothing and need no credentials —
  there is no model anywhere in them — and each prints the numbers it measured
  rather than a bare pass. `task test:rc`, or `task test:rc:full` to include the
  emulator (needs firebase-tools and a JDK 21+; also gated on
  `MAGMUX_FIREBASE_EMULATOR=1`).
- **A demo you drive: `task demo:rc`.** One command starts a session with a
  listener and attaches two independent clients to it — a terminal mirror and a
  browser page — decoding the same frames with the same code, so "one hub,
  several front ends" is something you can falsify by typing. Inside tmux it is
  a guest: it splits the pane you ran it in, magmux above and a driver below,
  and teardown removes only the panes it made. The driver is a small TUI with
  thirteen actions, each a real request that prints magmux's own response; two
  of them exist to be refused, because a `403` off the wire is the only honest
  way to show that the mirrors hold a credential that cannot type. It ships its
  own 89-check suite (`task demo:rc:test`) and costs nothing to run — no model,
  no credentials, no network.

### Changed

- **The repository is packages, and the install path changed with it.**
  `go install github.com/MadAppGang/magmux/cmd/magmux@latest` — the repo root is
  no longer a main package, and `@latest` without the suffix will not build.
  `brew install magmux` is unaffected. The ~8,350-line `main.go` is now
  `mux/` split by section, with the leaves (`pty`, `proc`, `sockdir`, `theme`),
  the MCP server (`mcp`), the hub, the transports, the plugin host and the two
  public packages (`protocol`, `client`) beside it. Import direction is enforced
  downward by a test, so nothing below `mux` can reach back into it — which is
  what lets the HTTP surface, the plugin host and the Firebase adapter each be
  tested against a bare hub with no terminal at all. No behaviour changed in the
  move; each step is verified by a mechanical content-equivalence proof under
  `test/reorg/`.
- **Every connection is now a hub subscriber with its own bounded queue and its
  own writer.** A client that stops reading fills its own queue and is
  disconnected; nobody else notices, and publishing never blocks. Teardown is
  bounded by one absolute deadline — backlogs are discarded and `results`,
  `shutdown`, EOF jump the queue — so the ordering every subscriber relies on
  holds whatever the backlog was.
- **Writes from one connection to one pane are now ordered.** Each (connection,
  pane) pair has a lane drained by a single goroutine, so two `send`s to one
  pane can no longer be typed into each other, and a lane outlives its
  connection: a one-shot client that pipes four lines into `nc -U` and hangs up
  gets all four delivered.

### Fixed

- **A rate-limited screen notification could be dropped for good.** A client
  watching a pane in `notify` mode is told at most once a second that the pane
  moved. If a change arrived inside that second and the pane then fell silent,
  the notice was discarded and never re-sent — the client sat on a screen it
  believed was current, with no way to discover otherwise. The framer now
  remembers a deferred offer and comes back for it. Found by the new
  `test/rc/case4-mcp.ts`, which types into a pane over HTTP and waits for the
  notification over MCP.

## [0.12.0] - 2026-09-15

### Changed

- **Homebrew installs a cask now, not a formula.** GoReleaser deprecated the
  formula path because the formulas it generated were a hack — they declared a
  source build and then installed a pre-compiled binary, which was the only way
  to reach Linuxbrew when it was written. It no longer is: Homebrew ships a
  Linux Caskroom, and the generated cask carries `on_linux` blocks for both
  arm64 and amd64, so the same four platforms are covered. Existing installs
  are migrated by `tap_migrations.json` in the tap, so `brew upgrade` finds the
  cask instead of silently finding nothing.

  Two consequences worth knowing. Casks have no `test` stanza, so
  `brew test magmux` no longer exists. And casks propagate macOS's download
  quarantine onto the payload where formulas never did, so the cask carries a
  hook that strips it — without it `magmux --version` prints nothing and exits
  while `brew install` still reports success.

### Fixed

- **The pilot broke its own gutter on long tokens.** A body carrying a
  transcript path or a URL emitted that token whole — 85 characters into a
  40-column pane — and the terminal soft-wrapped it with the continuation
  starting at column 0 with no gutter, breaking the exact vertical rule the
  layout exists to draw. It now hard-splits, matching the Go implementation of
  the same job that has always done so.
- **A recovered provider error could still decide the summary.** The flag was
  set on the first refusal and never cleared, so a run that recovered and then
  ended for an unrelated reason closed with "could not reach its model:
  <the old error>" — the same misattribution the mechanism exists to prevent,
  pointed the other way. It is now cleared by any later message that did not
  error. An error carrying no readable message is reported rather than passed
  over, so a rename in the upstream SDK surfaces instead of silently disabling
  detection.
- **The control panel's route table dropped its data on medium-width panes.**
  The state chip widened the row, and the layout drops the entire right-hand
  group rather than trimming it, so duration, sparkline and tool only appeared
  from 61 columns — leaving an 11-column band showing a long state label in
  padding and no moving information at all. A third width band keeps the data
  and shortens the label to pay for it, bringing the threshold to 50 columns:
  a 100-column terminal split in two.

### Internal

- `goreleaser check` runs in CI. Nothing validated the release config until a
  tag was pushed, by which point the tag is immutable and the failure costs a
  renumbered release. It is pinned to the same GoReleaser version the release
  uses, because a gate that validates a different version than the one that
  ships is not a gate.

## [0.11.0] - 2026-09-09

### Added

- **magmux tells its children which background it resolved**, as
  `MAGMUX_THEME=light|dark`. A TUI child never needed it — it queries OSC 11
  and magmux answers from the same resolution — but a child that is not a TUI
  had no way to ask, and so had to hardcode one background's palette. The
  export is appended after the inherited environment, so magmux's own
  resolution beats a `MAGMUX_THEME` set in the shell; `--theme light` under a
  dark shell no longer tells children the opposite of what magmux is drawing.
- **A staged multi-agent demo** (`task demo`, `demo/`). Three agent panes
  driven by one controller, with the control panel open — free, deterministic,
  and needing no API key. The agents are staged, but each files a real Claude
  Code transcript, so magmux attaches a real controller to every pane and the
  panel's `◀ IN` rows remain what magmux itself observed.

### Changed

- **The control panel reads as badges rather than coloured text.** Route states
  are filled chips, the interleaved stream carries a direction-tinted rule that
  a request's acknowledgement inherits, and each exchange is headed by the
  controller's step tag on the left and the state magmux observed on the right.
  The two chips are coloured from different sources on purpose: the panel's
  provenance rule is now legible at a glance instead of on a careful read.
- **The pilot screen splits its messages.** Every entry is a chip plus a body
  block under a direction-tinted gutter, so an instruction sent and a turn
  observed are distinguishable without reading either.

### Fixed

- **The pilot was illegible on a light terminal.** Its palette was truecolor
  chosen for a dark background, and body text was a near-white lavender — so
  the most important content on the screen was the least readable thing on it.
  Body text now follows `MAGMUX_THEME`, and falls back to the terminal's own
  default foreground when it is unset. Badges stay truecolor deliberately: a
  chip paints its own ground, so the only contrast that matters is ink against
  chip.
- **The pilot blamed itself for provider failures.** `pi` records a refused
  request as a *completed* assistant message carrying `stopReason: "error"` —
  `prompt()` returns normally and throws nothing. Watching only text deltas
  missed it entirely, so a dead API key surfaced as three empty turns, two
  nudges, and the summary "the pilot stopped without calling finish". The
  provider's own error is now reported, and nudging stops once one is seen.

[0.16.0]: https://github.com/MadAppGang/magmux/releases/tag/v0.16.0
[0.15.1]: https://github.com/MadAppGang/magmux/releases/tag/v0.15.1
[0.15.0]: https://github.com/MadAppGang/magmux/releases/tag/v0.15.0
[0.14.0]: https://github.com/MadAppGang/magmux/releases/tag/v0.14.0
[0.12.0]: https://github.com/MadAppGang/magmux/releases/tag/v0.12.0
[0.11.0]: https://github.com/MadAppGang/magmux/releases/tag/v0.11.0
