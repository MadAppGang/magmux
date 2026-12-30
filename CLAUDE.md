# magmux - Development Notes

## Build

```bash
go build -o magmux ./cmd/magmux          # the binary
go test -race -count=1 ./...             # the suite; run it ALONE
task test:rc                             # the six remote-control criteria, bun
task test:rc:full                        # …including the Firebase emulator
```

`./cmd/magmux`, not `.`: the repo root is not a main package. The installable
path changed with it — `go install github.com/MadAppGang/magmux/cmd/magmux@latest`.

`test/rc/*.ts` is the end-to-end validation suite: bun cases that start a real
binary with a real listener and drive it over HTTP, WebSocket, server-sent
events, the unix socket, `magmux mcp` on stdio and a Firebase emulator. Unlike
`test/ui/*` they cost nothing and need no credentials — there is no model
anywhere in them — so they are safe to run on any change. Criterion 3 and the
Firebase quarter of criterion 5 are gated on `MAGMUX_FIREBASE_EMULATOR=1`: they
need firebase-tools and a **JDK 21+** (firebase-tools 15.19.1 refuses anything
older and exits BEFORE it binds the port, so an older JDK looks like an emulator
that never came up), and they download an emulator jar on first run. Without the
variable they skip and say so. The same gate guards
`transport/firebase`'s `TestEmulatorEndToEnd`.

## Architecture

Layout: `cmd/magmux/main.go` is a thin shim. Its first statement dispatches
`magmux mcp` to package `mcp` (`mcp.Run`); otherwise it is
`os.Exit(mux.Main(os.Args[1:]))`. `buildinfo/` holds `Version` / `Commit`,
which GoReleaser sets with `-X github.com/MadAppGang/magmux/buildinfo.Version=…`.
The leaf packages `pty/`, `proc/`, `sockdir/` and `theme/` sit below `mux`,
and the MCP server is package `mcp` in `mcp/`; each is an implementation detail
of magmux with no API stability before v1. The two PUBLIC packages are
`protocol/` — the socket's error codes (`protocol.Error`, `Errf`, `CodeOf`,
`Code*`), event names and version; `mux/sockrpc.go` keeps `sockErr`,
`sockErrf`, `verbErrCode` and `sockCode*` as aliases of them — and `client/`,
the Go socket client (`Session`, `Dial`, `RunInstruction`) that `mcp` drives
sessions through, formerly `mcp/mcp_client.go`. `client/` also holds the ONE
socket discovery (`DiscoverSessions`, `SessionInfo`, formerly
`mcp/mcp_spawn.go`) and the one copy of the event-field helpers
(`EventString`, `EventInt`, `EventBool`; mcp's `evStr`/`evInt`/`evBool` are
aliases of them). `obsview/` is the session-observation document's WIRE —
its types and exact JSON tags (`wire.go`), `FromModel`, the one mapping from
the claudestate library's model onto it (`frommodel.go`), the `magmux agents`
table and `--json`, and `DisplaySafe` / `TerminalSafeJSON`, the one rule for
registry text reaching a person — below `mux`, because the CLI, the socket verb
and MCP's `list_agents` must share one renderer and `mcp` cannot import `mux`.
Everything else is package `mux` in
`mux/`, and `go test` runs each package with cwd = its own directory, so
`TestMain` builds `../cmd/magmux`. The one `internal` directory is
`internal/obs/` (the observation layer's host packages, below); it holds no
`mux` code, so the compiler does not stop a lower package importing `mux`:
`cmd/magmux/import_direction_test.go` (`TestImportDirection`) is that guard,
and `internal/obs/...` and `obsview` are among its guarded patterns
(`TestOnlyMuxObsFilesImportTheLibraryPipeline` holds the rest of §2.3's host
rules).

`claudestate/` is a SEPARATE Go module, `github.com/MadAppGang/magmux/claudestate`:
the Claude Code observation library magmux (and later tt) is built on. The
root's `./...` never descends into it, so CI runs it with its own steps, and
the root requires it BY VERSION — a pseudo-version of the last commit that
touches `claudestate/` until its first tag — never by `replace` and never by a
committed `go.work` (CI refuses both; "Pin is current" fails a library commit
whose re-pin has not landed). For local work across both, `go work init .
./claudestate && go work edit -go=1.26.1`, uncommitted (`.gitignore` has
`go.work`). Never rebase or amend a commit the pin names: a later library fix
is a new commit and a re-pin.
`test/reorg/r3.sed` is the rename map for the identifiers that changed name
when the leaves moved out; `test/reorg/r4.sed` is the same for `protocol` and
`client`.

The terminal core (formerly `mux/main.go`, ~8,350 lines) is split by section
into files in `mux/`; the tool-controller layer and the socket layer live
beside it. `test/reorg/r2-ranges.txt` maps every line of the old
`mux/main.go` to the file it moved to.

The core's sections, in the old file's order:

1. **Cell/Screen** — Cell struct (rune + Color + Attr), the viewport grid, and
   the scrollback ring behind it: `mux/cell.go`, `mux/screen.go`,
   `mux/scrollback.go` (the ring, and scroll mode)
2. **VT Parser** — DEC ANSI state machine (port of vtparser.c), handles CSI/ESC/OSC/C0: `mux/vt.go`
3. **Pane** — Binary tree layout node, owns PTY + Screen + VT parser: `mux/pane.go`
4. **PTY helpers** — Raw /dev/ptmx + ioctls (no CGo): package `pty`, platform bits in `pty/pty_darwin.go` / `pty/pty_linux.go`, `pty.SetWinSize` in `pty/pty.go`
5. **Renderer** — ANSI escape code output with dirty-flag optimization: `mux/render.go`
   (also `renderLoop`, `render`, `writeTerm` and `renderLocked`)
6. **Multiplexer** — Main event loop, input routing, mouse handling, SIGWINCH:
   `mux/mux.go`; the layout builders, grid-file parser and grid exit handling in
   `mux/grid.go`; socket IPC in `mux/socket.go`; `open_pane` / `close_pane` in
   `mux/dynpanes.go`; `Main` and flag parsing in `mux/cli.go`
7. **Selection** — Mouse drag text selection + clipboard copy (OSC 52 + pbcopy): `mux/selection.go`
   (also `parseSGRMouse`)
8. **Chrome** — the panel/status-bar toggles (`Ctrl-G p` / `Ctrl-G s`),
   `statusRowsLocked` / `reflowLocked`, and the status bar's panel digest:
   `mux/chrome.go`.
   magmux's default is to show none of itself: a lone session pane is a bare
   terminal, because `renderBorder` only ever paints a SPLIT node.
9. **Size** — the virtual screen size decision and the dry-run fit
   (`screenSizeLocked`, `applySizeLocked`, `checkScreenSize`, `treeFitsLocked`):
   `mux/size.go`; the `resize` op, manual mode and `Ctrl-G r`: `mux/resize.go`.

Socket lifecycle:

- `sockdir/sockdir.go` (package `sockdir`) — where the socket is bound (`--sock-dir` / `MAGMUX_SOCK_DIR`)
  and the startup sweep that removes pid-named sockets whose owner is provably
  dead. Free functions, no `*Magmux`, no locks. `Resolve` is the ONE resolver
  for the flag and the env, used by `mux.Main` and `mcp.Run`; an unusable
  directory is an error (exit 1, stderr), never a fallback to `/tmp`. `Dir`
  reads nothing at package init.
- `unixsock/` (package `unixsock`, std only) — `Listen` and `Dial` at ANY path
  length; every bind and dial of a magmux socket goes through it
  (`mux/socket.go`, `client.Dial`, `mcp`'s `probeSocket`). A path under
  `sizeof(sun_path)` takes the direct call. A longer one is addressed by a
  short alias: on darwin the base name, on a NEW goroutine that locks its
  thread, `__pthread_fchdir`s it and never unlocks, so the runtime discards
  the thread and no revert exists; on linux `/proc/self/fd/<dirfd>/<name>`.
  Never a process-wide `chdir`: other goroutines and forked children would see
  it (`TestPerThreadCwdDoesNotLeak`). On the long branch the listener does not
  unlink on Close and `Addr()` is the alias, so the caller removes the file by
  its real path, which `serveSocket` and `Main` always do.
- `mux/socket.go` — `listenSocket` (reaper sweep, stale remove, bind) runs
  SYNCHRONOUSLY in `Main` before any pane or plugin forks, and a failed bind
  exits 1; `serveSocket` is the accept loop and its teardown, on a goroutine.
- `mux/viewsock.go` — `--view-sock`: a second listener at `magmux-<id>.view`
  (NOT `.sock`: `magmux mcp` and claudish discover sessions by
  `magmux-*.sock`), bound right after the control one and fatal on failure,
  closed by `serveSocket`'s teardown. Its connections are `Caller.ReadOnly`,
  and `viewerGate` runs on the RAW message before `handleSocketMsg`, because
  the legacy verbs never reach `hub.Call` and its class check
  (`TestViewSocketIsReadOnly` fails with the gate off: a viewer's `send` is
  ok). The rule is `auth.Store`'s, the view token's, so a plugin op the plugin
  calls `read` still needs `--view-op`. A viewer never sets `driving`.
  On an observing magmux a viewer is OFF-BOX for X5: `panelReadableBy` is
  `Transport == "socket" && !ReadOnly`, and `viewerGate` refuses `agents`
  explicitly, because an unregistered verb otherwise falls through it and
  `agents` is deliberately not an op. Both leaked until the 0.19.0 merge was
  checked against X5 (`TestTheViewSocketIsOffBoxForThePanelAndTheAgentsDocument`).

Tool controllers:

- `mux/controller.go` — the `ToolController` interface and the `Snapshot` /
  `ControllerState` surface every controller produces, plus the optional
  `InputNotifier` interface.
- `mux/controller_claude.go` — observes a Claude Code pane by tailing its JSONL
  transcript under `~/.claude/projects/`.

The input gate (magmux owns input readiness for a Claude Code pane):

- `mux/inputgate.go` — `gateBasis`, `editorOverride`, `gateDecision` and
  `inputGateOf`, the ONE predicate.
- `mux/inputgate_send.go` — the gated delivery: `classifySend` (classes and the
  Enter-position rule), `deliverGated` (gate, token, typing, box check, Enter,
  acceptance), `sendReport`, `sendBudget`.
- `mux/controller_claude_input.go` — the Claude controller's `InputGate`:
  `decideReadiness` (rules a–i), `CheckBox`, `InputAccepted`, the registry.
- `mux/claude_screen.go` — `parseClaudeScreen`: the box, history entries,
  dialogs, `-- INSERT --`; `inputKey`, the one normaliser.
- `mux/ttywatch.go` — the termios history sampler; `pty/termios.go` —
  `pty.ReadMode`, the slave's termios read through the master.
- `mux/claude_launch.go` — the POSIX lexer, `claudeLaunchOf` (direct or not)
  and `rewriteClaudeLaunch`; `mux/claude_settings.go` and
  `sockdir/settings.go` — the merge, the private settings copy and its sweep.
- `protocol/reasons.go`, `protocol/sendbudget.go` — the reason strings and THE
  send budget; `hub/exec.go` — `Hub.ExecContext`.
- `mux/claude_e2e_test.go` — V1.1–V1.6 against a REAL Claude Code, never run
  in CI. It compiles only under the `claude_e2e` build tag AND runs only with
  `MAGMUX_CLAUDE_E2E=1`, so the default suite holds no test that reads the real
  Claude config or runs `claude`; it is the one file allowed to carry the tag:

  ```bash
  MAGMUX_CLAUDE_E2E=1 go test -tags claude_e2e -run TestClaudeE2E -count=1 -timeout 30m -v ./mux/
  ```

Controlled sessions (an external AI agent steering a pane):

- `mux/pilot.go` — the `send` socket verb and PTY injection. The inbound half.
- `mux/control.go` — the control panel: the OUT/IN log of pilot↔session traffic,
  painted into a PTY-less pane.
- `pilot/pilot.ts` — the pi.dev agent that does the steering, with its
  toolbox replaced by `send_to_session` + `finish`.
- `pilot/magmux.ts` — its socket bridge.
- `test/ui/case3.ts` — the visual end-to-end case for the whole loop.

Remote control (a browser, an agent or a phone driving a session from off the
machine). The shape is hexagonal and the direction is strictly one way: `mux`
registers itself INTO the hub and the adapters, and nothing below `mux` has ever
heard of a `Pane`, a `Screen` or a `treeMu`. That is what
`cmd/magmux/import_direction_test.go` enforces, and it is why every one of these
packages can be tested against a bare hub with no terminal at all.

- `hub/` — the application port. `hub.go` is the op REGISTRY (name → spec + func,
  per source), `call.go` the call path and the watch verbs, `sub.go` one
  subscriber (bounded FIFO, one writer goroutine, the teardown cut), `lane.go`
  per-(Sub, pane) ordered delivery, `watch.go` the `Watcher` interface `mux`'s
  streamer implements.
- `mux/stream.go`, `mux/frame.go`, `mux/input.go` — the live screen: the
  readLoop hook, one framer goroutine per WATCHED pane, the row/run encoding,
  and the `input` op.
- `mux/ops_builtin.go`, `mux/sockrc.go`, `mux/sockconn.go` — the built-in ops as
  hub ops, the `ops`/`call`/`watch` verbs, and the socket connection as a Sub.
- `mux/remote.go` — the ONLY place `mux` and the transport packages meet:
  `--listen` becomes a token, a TLS pair and a bound listener, in that order.
- `auth/` — tokens (generate, load, constant-time check), the view token, the
  single-use tickets that keep a raw token out of a URL.
- `transport/ws/`, `transport/sse/` — the RFC 6455 codec and handshake, and the
  SSE reader/writer. Both pure and fuzzable.
- `transport/httpapi/` — the server: REST, `/v1/events` (SSE), `/v1/ws`, the
  auth/Origin/Host/CORS middleware, and the protocol-code → HTTP-status map.
- `transport/firebase/` — the Realtime Database mirror and the verified inbound
  commands.
- `plugin/` — the plugin host: spawn, registration over the ordinary socket,
  invoke routing, limits, death. `mux/controller_plugin.go` is the pane-side
  half, where a plugin becomes a pane's controller.
- `mcp/rc.go` — panes and plugin event rings as MCP resources, and plugin ops as
  dynamic MCP tools.
- `protocol/` — the PUBLIC wire types shared by all of them: errors and codes,
  event names, `OpSpec`, `Frame`/`Line`/`Run`, the `plugin.op` ↔ `plugin__op`
  name grammar.
- `client/` — the PUBLIC Go socket client, plus the plugin SDK.
- `examples/plugins/ticket-runner/` — the demo plugin (TypeScript, bun) and its
  SDK. `examples/firebase/` — the emulator config, the shipped security rules
  and the committed HMAC vector.
- `test/rc/*.ts` — the six end-to-end validation cases.

Session observation (what every agent session on the machine is doing, whether
or not magmux started it):

- `claudestate/` — **the library, and everything Claude-specific lives there.**
  `model` (the `Session`, `Key`, `Fleet` values, no JSON), `ports` (what a host
  implements: `ProcessOracle`, `PaneLocator`, `PaneActivity`, `PaneShell`, the
  `Clock`; a nil port is UNDETERMINED, never a negative), `stage` (the per-session
  stage contract a host stage implements), `claude` (the CONTRACT: every decoder
  of Claude Code's files, the one place a Claude literal is spelled), `join` (one
  session per key — K1–K4 from one record's own fields — and one effective
  status), `watch` (file changes: its own kqueue backend on darwin, fsnotify
  elsewhere; the arm/verify/release protocol and the descriptor budget), `verdict` (the attention ladder), `pipeline` (the coordinator, one
  actor per session key, the hub, `Exec` and `OnEffects`), `proclive` (the
  `kill(pid,0)` oracle). It reads `sessions/`, `jobs/` and `projects/` under the
  Claude root and is **READ-ONLY** by its own guard (G2): nothing is created,
  written, renamed or removed, not even a temp file. No mutexes, no atomics and
  no ticker anywhere in it, each held by a source guard (G3–G5). Its architecture,
  its D-rows (D1–D15) and its contract are the session's `architecture.md`; the
  library's own `doc.go` states the import DAG.
- `mux/obspane.go` — magmux's side: the ports by `model.PaneRef` (magmux's pane
  id in decimal, ADR-X1) — the ancestry walk (the pane's pid is the SHELL's and
  a session's is the tool's, so they are never equal), pane liveness, activity,
  the OSC 133 shell state — the `launchdir` host stage (the ONE source of a
  session's `launchDir`: the directory magmux spawned the pane in, never the
  record's live `cwd`), and the pipeline's start/stop. Opt-in via
  `MAGMUX_AGENTS=1`, because the repository's own end-to-end tests spawn the real
  binary and may not read a live registry or probe a live pid.
- `mux/obscmd.go` — `magmux agents`, the same pipeline as a standalone command,
  with `--root`/`--jobs`/`--projects`. No flag: the whole Claude root
  (`ports.RootFromEnv`). Any flag: each named tree, and an omitted `--jobs` is
  OFF when `--root` was given, so a staged registry never pulls in the real jobs
  tree. `obscmd.go` and `cli.go` are the only two files that call
  `proclive.New()` (`TestNoTestCanReachTheSignalOracle`).

Two magmux-side rules there are applications of invariants already below, and
both were deliberately broken and caught: the ancestry walk snapshots pane pids
under `treeMu.RLock` and does its syscalls with the lock RELEASED, and
`PaneAlive` means `!closed` — a `dead` pane is alive (the process is the other
gate) and a `hidden` pane is alive (hidden is a fact about chrome).

A third, since fix round 2: **a REAPED pane contributes no pid to either pane
table** — `panePIDs` skips `p.reaped`, and the socket table skips a pid-bearing
entry whose `state` is `completed` or `failed`, which `buildPaneResultsLocked`
only reports once the child is reaped. The pane keeps its id and stays alive;
only its NUMBER goes, because after `cmd.Wait` the kernel may hand it to anyone,
and a session under the new owner was being attributed to the finished pane (and
focused there). The condition is `reaped`, not `dead`, for the reason the `-w`
race section gives: a dead-but-unreaped child still holds its pid and may still
be running. `TestAReapedPaneClaimsNoSessionThroughItsOldPID` fails with `dead`
substituted in either table.

The WRITE half — the only thing in that layer that changes anything:

- `internal/obs/act` — the action vocabulary, the policy, the gate and the
  audit trail. `Gate.Do` is the one path to an actuator: decide, record,
  act, record.
- `internal/obs/navigate` — the one live actuator, a host stage in the library's
  chain (`navigate.Factory`), with the one write port (`navigate.PaneFocuser`).
  It focuses the pane a session runs in and does nothing else.
- `mux/obsact.go` — where the gate and the audit writer live: ON the
  pipeline's coordinator goroutine, through `Pipeline.Exec` for an action and
  `Config.OnEffects` for a notification, which is what keeps `act.Writer`'s one
  owner. An action reaches the navigate stage on the session's own actor
  through `Ops.Call`, found by name (`actuatorOver`); the library knows nothing
  of `act`. The announcer type-asserts each effect to `notify.Note` — that
  assertion IS the hand-off — and returns a `ScopeHost` problem for every note
  it could not record or deliver; the library carries those to every
  subscriber on the next delivery and wakes itself once to do it.
- `mux/obsfocus.go` — `magmux agents focus TARGET`, plus `Magmux.obsFocusSession`,
  which is magmux's own entry to the same gate. Nothing on a keyboard, the
  socket or MCP calls it yet, so its only callers are tests (review r1 #14a).
  `agents focus` reaches the same gate by its own route. The `model.Key` the FIRST read
  resolved is the only identity the second read and the action use. Since
  background jobs became rows, an exact session id can name two sessions (two
  processes on one id, or a job and its resume): that is refused through
  `oneOf`, naming every pid and job (D12), never answered with the first match.
  A pid target matches `Session.PID` or any claimant; pid 0 names no process.
- `mux/obssock.go` — the pane ports answered over the SOCKET, which is what lets
  `magmux agents focus` work from outside any magmux. It needs no new verb: the
  connect-time aggregate already carries every pane's id and its child's pid
  (`buildPaneResults`), that pid is the SHELL's, and `focus` already takes a
  pane id. `walkToPane` is the ONE ancestry walk both pane tables use. A pane
  id is unique within one magmux and NOT across several (every magmux has a
  pane 0), so the socket table keeps the socket beside every pane pid, and
  `obsFocus` names the session first, narrows the table to the magmux its
  ancestry reaches (`forSession`), and only then builds the pipeline that acts.
  Until fix round 1 it flattened pid -> bare id and refused most sessions as
  ambiguous on any machine running two magmuxes.

The SINKS — where a person sees the document without running a command:

- `mux/obssink.go` — the one hub subscriber magmux runs, the `obsStore` it keeps
  for the surfaces that answer a question, and `fleetPayload`. The socket verb
  is `agents` in `mux/sockrpc.go` — SOCKET-ONLY, not a hub op, so no view token
  reaches it — and the MCP tool is `list_agents` (`mcp/mcp_agents.go`); both render
  the SAME `obsview.Fleet` (the sink stores `obsview.FromModel` of each
  delivery, once), and `list_agents` calls `obsview.WriteFleetTable` — the
  CLI's own renderer, below `mux` because `mcp` cannot import `mux` — so "one document, three renderings" is a property rather than a
  promise. `TestTheThreeSurfacesAgree` walks one document through all three.
  The socket and MCP payloads carry the fleet document ONLY; a host problem
  reaches the panel's count and a streaming `magmux agents`'s stderr
  (`TestAHostProblemFromOnEffectsReachesTheSinkThePanelAndTheCLI`).
- **The wire is pinned (H6).** `obsview/golden_test.go` holds the JSON of every
  scenario to goldens recorded by the PRE-library code (`testdata/golden/magmux`
  over `internal/obs/testdata`, `testdata/golden/tt` over the library's tt
  scenario roots), each directory's `MANIFEST` pinning every input byte. Every
  difference is cited in `obsview/wirechanges.go` by golden, row and field with
  the decision row that made it (D2 colour, D6 job rows and the `job` member,
  D11 id-less rows, D12 merged claimants), and a citation that names no real
  difference fails too. A golden is never re-recorded to make a difference
  go away.
- `mux/obspanel.go` — the panel's attention view (see the wire-tap invariants).
- `obsview/display.go` — **the one rule for registry text reaching a person.**
  `obsview.DisplaySafe` neutralises C0, DEL, C1 and invalid UTF-8 (whitespace to a
  space, the rest to a VISIBLE U+FFFD), and the table, the panel and the
  notifier all call it; `obsview.TerminalSafeJSON` escapes the DEL and C1 characters
  `encoding/json` writes raw, which changes no decoded value. A session name can
  be generated from conversation content, so it is attacker-influenced text.
  Until fix round 2 only the notifier neutralised it — privately, and without
  C1 — and `magmux agents` wrote an OSC 52 clipboard write in a name to the
  terminal byte for byte. Apply it at the RENDERER, never at decode: the
  document keeps what the tool wrote, and `StatusRaw` is the only truth for an
  unrecognised status. `TestTheNotifierHasNoPrivateCopyOfTheRule` keeps the
  second copy from coming back.
- `internal/obs/notify` + `mux/obsnotify.go` — R4.4. The DECISION is a per-session
  host stage that also implements `stage.Waker`, so a `delay` is served by a
  one-shot alarm rather than by a timer sweep, and the "announce once per
  EPISODE" latch is per-session state in the actor. It triggers on
  `WaitingApplies()` — waiting, or a background job `blocked` — and its
  dead-process gate applies only to a session no job claims (verdict Rule 1's
  scope: for a job, the effective status already weighed the serving process).
  Its `Note` is a `stage.Effect`. Delivery is `osascript`, through
  `mux/obsact.go`'s announcer on the coordinator's goroutine. Each delivery
  is bounded by the port, because the pipeline starts no timers, and the whole
  batch of one cycle by `notifyBatchBudget` (one port bound): a note the budget
  cuts off is recorded as not sent and rides out as a `ScopeHost` problem, and
  so does a note whose delivery failed or that no port could deliver. **Each of
  those is FINAL for its episode.** The stage latches the episode when it emits
  the Note, not when the banner appears, so the session is not announced again
  until it leaves the waiting state and comes back. The panel's problem is
  the only notice. One delivery that runs to its timeout spends the whole
  budget, so a burst behind a hung `osascript` loses every banner after the
  first. This is deliberate: un-latching needs the announcer to reach the
  session's actor, and `OnEffects` cannot `Exec` (its context is reentrant).
  A larger budget would undo the stall bound. Coalescing a burst into one
  banner is a product decision nobody has taken (review round 2, #6).
  Before review round 1, a startup burst cost one bound per waiting session,
  back to back, on the goroutine that serves every cycle and every
  `agents focus`.

**The control panel is ON-BOX ONLY for the life of a magmux started with
`MAGMUX_AGENTS=1`** (claudestate architecture ADR-X5). Its attention view draws
the document the `agents` verb keeps socket-only, so `Main` reads
`MAGMUX_AGENTS` ONCE, writes it into `Magmux.panelPrivate` on the struct
literal — before `init()`, the socket, the hub, the Streamer or the Firebase
mirror exist — and passes the same value to `startObservationIfEnabled`. No
transition exists to race and nothing ever needs evicting. `refusePanelOffBox`
(`mux/obspane.go`) is the one refusal: `Streamer.Watch`, `sockCapture` and
`sockTranscript` answer `panel_private` to any caller whose `Transport` is not
`"socket"` (a zero `Caller` fails closed), and `watch_all` / a pane opened later
reach it through `Sub.Watch`, so for them it is a skip. `startObservationWith`
refuses a public panel (`errPanelPublic`), checked THIRD so the "already
running" and missing-registry errors are unchanged. The zero value is today's
public panel, so every struct-literal test is unaffected; a test that starts
observation says `panelPrivate = true`. `TestNoReadOpServesThePanelOffBoxWhileObserving`
fails when a `ClassRead` op that takes a pane is registered without a case.
Note that a socket `call` reaches the hub with the Sub's own Caller (no
per-message `Client`); only direct socket verbs carry `callerFor`'s `Client`.

### Actuation invariants (`internal/obs/act`)

- **Three of the four action tiers are HARD-DISABLED, and "nothing implements
  it" is not disabled.** `approve` (R5.2), `send` (R5.3) and `lifecycle` (R5.4)
  are named in the schema and refused by `Tier.Deferred` — which the gate
  consults BEFORE any policy is read, and again against the verb's own
  declaration. So a config saying `lifecycle = "always"`, a caller passing a
  gentler tier, a matching rule and a middleware eagerly declaring the verb
  under its own tier all fail to enable it, and
  `TestEveryDeferredTierRefusesEvenWhenEverythingSaysAlways` proves it against
  an actuator that declares and implements all four. A middleware declaring
  the verb under a GENTLER tier is refused by the verb table (next bullet but
  one), not by `Deferred`. The reason is §5's two incidents (16 sessions
  destroyed twice over) and the fact that R5.4 is irreversible. Enabling a
  tier is a deleted case in `Tier.Deferred`, an entry in `verbTier`, and an
  actuator — one package and one reviewer.

- **A refusal is a REFUSAL, never a silent no-op.** No path out of `Gate.Do`
  declines and returns a nil error, `ask` included — it returns
  `ErrNeedsConfirmation` to whoever asked, and THAT surface obtains consent,
  because a background pipeline that can raise a prompt can be socially
  engineered into raising one. A caller that asked for a restart and got
  silence cannot tell it from a restart that happened.

- **A verb's tier is MAGMUX's, in a closed table — not the actuator's and not
  the caller's.** `verbTier` in `internal/obs/act/action.go` is a switch whose
  only entry is `focus -> navigate`. The gate resolves the verb in the target's
  own `Capabilities()`, then refuses a verb the table does not contain
  (`ErrNotCapable`) and a declaration filing it under a different tier
  (`ErrTierMismatch`), and only then holds the caller's tier to the same
  table. Policy is evaluated against the table's tier. So an actuator cannot
  escalate by declaring `restart` as navigate, and a caller cannot escalate by
  naming a gentler tier. **This was documented before it was true:** until fix
  round 1 the gate trusted the declared tier, and a `restart` declared as
  navigate ran under the default posture while this file said it was refused.
  `TestAnActuatorCannotRunADangerousVerbByFilingItUnderABenignTier` is the
  direction that had never been tested. What the table does NOT do: it ties a
  NAME to a tier, and cannot tell whether an actuator's `Do` does what the name
  says — an actuator that sends a keystroke under the verb `focus` passes it.
  Reviewing the actuator is that defence. Adding a verb is an edit to the
  switch and to `TestTheVerbTableIsClosed`, deliberately. The audit line
  records the table's tier for the same reason — a record that repeated the
  caller's or the actuator's word would misreport exactly the case the check
  exists for. **That was not true on every path until fix round 2:** a `focus`
  requested under a deferred tier was refused at step 2, before the table was
  read, and filed as a lifecycle action refused because R5.4 is deferred. The
  table is now resolved on `Do`'s first line, every record carries its tier
  when it knows the verb, and a known verb requested under any other tier is
  `ErrTierMismatch` BEFORE the deferral check — shipping R5.4 would not make
  "focus as lifecycle" runnable, so deferral was the wrong reason to give. A
  verb the table does not know is still refused as deferred, under the
  caller's tier, because there is no table entry to contradict it.
  `TestARefusalOfAKnownVerbIsAuditedUnderTheTablesTier`.

- **The zero value of everything here REFUSES, and that is the invariant most
  easily lost.** Every unit test in this repository builds its structs as
  literals, so a permissive `Stance(0)` would be invisible in all of them:
  `act.Policy{}` appears wherever a caller says nothing about policy, and with
  index 0 permissive every existing test keeps passing while an unconfigured
  pipeline authorises actions. `act.Default()` — NOT the zero value — is
  R6.1's "navigate freely, everything else asks", and a caller that wants it
  says so. The same rule covers `Requester(0)`, which refuses because an action
  whose surface cannot be named cannot be audited.

- **The audit trail is NOT under `~/.claude/`, and cannot be pointed there.**
  It is `${XDG_STATE_HOME:-~/.local/state}/magmux/sessions-audit.jsonl`, and
  `act.NewWriter` refuses any path with a `.claude` element or under
  `$CLAUDE_CONFIG_DIR` — checked on the ABSOLUTE path, with elements compared
  case-blind, and the writer keeps the absolute path it checked. Both halves
  were missing until fix round 1, so `--audit trail.jsonl` from a shell inside
  `~/.claude` wrote there, and `~/.CLAUDE/…` passed on a Mac whose volume is
  case-insensitive (the default). A relative `XDG_STATE_HOME` is ignored, as
  the XDG spec requires. The guard reads no file and opens nothing; a RELATIVE
  path costs `os.Getwd`, which stats `.` — a read of metadata, which NFR1 does
  not forbid. `~/.claude/magmux/` was separately approved and is still the
  wrong default: a log that needs an exception to a rule stated as absolute is
  worse than one that does not.

- **An action that cannot be recorded does not happen.** The attempt line is
  written BEFORE the act, so a crash mid-action leaves a record with a null
  outcome — "we tried this and do not know what happened", which is the state
  an operator needs. An append-only trail cannot then be amended, so the
  outcome is a SECOND line referring back by `ref`; sharing one `seq` was the
  first shape and left a reader unable to say which line is seq 41. A failing
  or absent auditor refuses the action (`ErrUnaudited`), which really does make
  focusing a pane impossible on an unwritable state directory, and is the right
  side of that trade.

- **An UNKNOWN outcome is recorded as `done: false`, and that is a known
  limitation.** The library's acceptance rule (`pipeline.Exec`, `Ops.Call`):
  once the actor has the focus, a caller whose context ends gets
  `pipeline.ErrOutcomeUnknown`, because the focus may still complete. `Gate.Do`
  files it like any other actuator error, as an outcome line with
  `done: false` and the error text. Only that text says "it may have run", so
  a reader keying on `done` reads "not done" about a focus that then moved the
  keyboard. It is unreachable in production today: the one production caller,
  `magmux agents focus` (`mux/obsfocus.go`), passes `context.Background()`,
  so no caller's context ever ends. `obsFocusSession` takes a context, but
  only tests call it. Closing it means giving the trail a third outcome,
  which is a schema decision, and the decision so far is not to make it.
  `TestAnOutcomeUnknownWearsANotDoneShape` pins the limitation, so closing it
  FAILS a test instead of passing unnoticed.

- **The config file is JSON on REVERSIBILITY grounds, not on merit.** R6
  sketches it in TOML and TOML is the better format for a file whose purpose is
  recording rules a human wrote and will want to annotate — JSON has no
  comments, which cost the migrated test data its provenance headers. What
  decided it is the dependency pin: a TOML library would be a fifth module and
  `TestDependencySetIsExactlyWhatWasDecided` exists so a fifth is a deliberate
  decision in a diff that says so. JSON-now-TOML-later is one file
  (`act.FileLoader`) against an unchanged `act.Policy`; a dependency added
  without the decision has already defeated the gate. R6.3 stays a property of
  `act.Load` — a nil loader and a failing one both yield `act.Default()`, the
  failing one's value discarded ENTIRELY rather than partially applied — and
  the file adds the two concrete cases: an ABSENT file is the default and NO
  error, because that is an unconfigured machine; an UNPARSEABLE one is the
  default WITH an error, because the user wrote something that is not in force.
  `DisallowUnknownFields` is deliberate and is the quiet half: `"navigte"`
  silently ignored is a rule that never applies and no way to find out. The
  same reasoning covers a rule's PATTERN since fix round 2: R6 writes
  `"cwd": "~/mag/**"`, a launch directory never contains a `~`, and the loader
  stored it literally, so the spec's own rule could never match. `expandHome`
  now expands a leading `~` at LOAD; no usable home (unset, or not absolute) is
  a load error, and `~name/…` is refused rather than kept — both the
  "discarded, default in force, said out loud" outcome, never a silent miss.
  Matching (`matchPath`) still expands nothing, so a rule has one spelling in
  memory and it is the absolute one. The parse errors' "write one of" hints are
  built from the enums (`enumSpec.accepted`) since the same round; parseTier's
  hand-typed one recommended `send_input` and `restart`, which it refuses.

- **A notification is audited like an action and is NOT one.** `verb: "notify"`,
  `tier: null` (it belongs to no action tier — it changes nothing on any
  session and is aimed at the HUMAN) and `requestedBy: null` (nothing asked;
  the policy did). Neither null is reachable on an action line reached from
  OUTSIDE this process — `Gate.Do` refuses an unnamed requester at step 1 and
  `TierUnknown` matches no capability — so the two kinds of line are
  distinguishable without knowing how either was made. **One in-process path
  collides, and this file said otherwise until it was measured:** `Gate.Do`
  builds its record BEFORE step 1, so a caller passing the reserved verb with no
  surface and no tier is refused at step 1 and writes verb `notify`, a null tier
  and a null `requestedBy` — a suppressed notification's shape exactly, down to
  `event: refused`, the two differing only in the prose of `policy.rule`. It
  takes a programming error in magmux to reach, nothing outside the process can
  reach `Gate.Do` at all, and `TestAReservedVerbWithNoSurfaceWearsANotificationsShape`
  pins the limitation so that closing it FAILS a test rather than passing
  unnoticed. Closing it means a structural discriminator — a dedicated requester
  for the policy, a distinct event for a notice, or refusing the reserved verb
  before the record is built — and each changes the trail's schema, so it is a
  decision and not a tidy-up. The same rule applies as to an action: the attempt is
  written BEFORE the port is called, and a notification that cannot be recorded
  is NOT SENT. The episode stays latched when that happens, deliberately: an
  unwritable state directory is a standing condition, and un-latching would
  turn one broken directory into a notification storm caused by the failure to
  record a notification. It rides out to every sink as a problem instead.

### Generic-tier invariants (`tcgetpgrp`, OSC 133 — `mux/obsshell.go`)

- **Foreground-group equality is worth NOTHING until the `jobControlProven`
  latch has seen a flip.** `spawnPTY` runs `/bin/zsh -l -c '<cmd>'`, so every
  `-e` pane is a NON-INTERACTIVE shell, and a non-interactive shell IS the
  foreground process group for the entire run of every command it is given.
  Measured: `zsh -l -c 'sleep 2'` reports `fg == leader` in every reading while
  sleep runs. Without the latch every `-e` pane reports a permanently idle
  shell, and a wrong "idle" is worse than "undetermined" because a user acts on
  it. The latch sets on the FLIP — the foreground group leaving the session
  leader and coming back — it is per pane (`Pane.shell`, under `p.mu`), it only
  ever sets, and a pane that never flips stays undetermined forever. Do not
  close that with a timeout: waiting longer does not make an ambiguous reading
  unambiguous.

- **`LivenessNo` means "the shell is not at a prompt", NOT "work is
  happening".** vim, htop, a REPL and Claude Code itself hold a foreign
  foreground group for hours while waiting for a human. Mapping it to
  `StatusBusy` would report "no attention needed, it is working" about exactly
  the session that needs someone; the tier answers UNKNOWN when the pane is
  also silent and says which half it knows.

- **OSC 133 is NOT a writer of `inputReady`, and that is a decision.** Pane
  idleness has two sources reconciled by `applyTerminalIdle`, ordered so the
  state cannot oscillate, and the OSC handlers beside it (OSC 9, `777;notify`,
  `633;B`) are inputs to that merge. `133;A/B/C/D` feed the observation layer
  through the pull port and nothing else. Wiring them into the merge is
  defensible on its own terms — a shell at a prompt IS waiting for input — but
  it is a change to magmux's existing behaviour for every shell pane, and `-w`
  fires on `inputReady`, so a `-e` pane would be "done" the moment its shell
  drew a prompt. `TestOSC133IsNotAThirdWriterOfInputReady` pins it, with
  `633;B` as the positive control.

- **The parser costs one prefix test and allocates nothing.** The case lives in
  `handleOSC`, which is reached only at OSC TERMINATION — printable characters
  never come near it — and `noteShellMark` slices the string `handleOSC` had
  already built. The exit status is stored as `int` + `bool` on the pane and
  materialised into the model's `*int` once per OBSERVATION, so no pointer is
  allocated per finished command. Measured at 1 alloc/op against an ignored OSC
  of the same length, which is the pre-existing `string(vt.oscbuf[:n])`. That
  holds for a NON-numeric status too (`133;D;SIGINT`) only since fix round 1:
  the status went through `strconv.Atoi`, whose rejection path allocates a
  `*NumError`, and the only allocation test fed it a number. `parseExitStatus`
  now scans digits by hand and `TestParseExitStatusAgreesWithAtoi` holds it to
  exactly what Atoi accepts.

- **Direct evidence can only ever WITHDRAW a conflict.** The conflict rule is
  still "the record says busy and the pane has been silent for a full minute",
  with one clause added: the inferred tier must actually have concluded idle. A
  pane whose shell says a command is still running agrees with the record, so
  there is nothing to publish. Raising a conflict FASTER on at-prompt evidence
  was rejected — a shell back at its prompt while a record says busy means the
  tool's process is gone, which the liveness gate reports directly and
  attention rule 1 acts on first.

## Key Design Decisions

- **TERM=screen-256color** — Apps self-limit to supported escape sequences. This eliminates the need to handle Kitty keyboard protocol, xterm extensions, etc.
- **Dirty-flag rendering** — Only redraw when pane content changes. Idle panes cost zero CPU/IO.
- **Mouse: tmux model** — Click switches focus. Drag selects text (normal mode). Alt-screen apps get mouse forwarded.
- **No ncurses/tcell** — Raw ANSI output. Simpler, fewer dependencies, full control.
- **Color type** — Supports default (-1), indexed (0-255), and truecolor (RGB) in a single struct.

### Scrollback invariants

- **Only the PRIMARY screen records, and that decides the feature's reach.**
  `scrollUp` files an evicted row into `Screen.sb` only when `sbCap > 0 &&
  top == 0 && bot == s.rows`. The alternate screen is a separate `*Screen` built
  by `newAltScreen` with `sbCap = 0`, so an alt→primary round trip cannot touch
  the primary's ring — which is what stops `vim` flushing a shell's history, and
  is what every terminal does. Say it out loud when documenting this: **Claude
  Code runs in the alt screen**, so an agent pane has little or no scrollback
  and `read_pane transcript:N` stays the authoritative history for it.
  Scrollback is for shell panes — builds, test runs, dev servers. The
  `top == 0 && bot == s.rows` half is the same rule for DECSTBM: a child
  animating a region under its own header is redrawing a frame, not scrolling
  output off.

- **`scrollUp` is the hottest path in the parser and must not allocate.** The
  evicted row and the new bottom row are SWAPPED, as they always were; the only
  change is that the swap partner comes from `pushScrollback`, which hands back
  the row it is about to drop. Allocation happens only while the ring is filling
  (once per eviction, at most `sbCap` times) and when a recycled row is the
  wrong width after a resize. `TestScrollbackIsAllocationFreeOnceFull` pins it
  at zero.

- **Scrollback is CONTENT: `p.mu`, never `treeMu`.** `Pane.capture` /
  `captureAt` keep their "caller must NOT hold p.mu" contract — they take the
  lock, copy rows to strings, and do every join and cut outside it.
  `renderLocked` holds `treeMu.RLock` and takes `p.mu` for `sbOff`, which is the
  legal order.

- **`viewRow` is the ONE mapping from (offset, viewport row) to cells.** History
  and the viewport are one document — `sbRow(sbLen-1)` sits directly on top of
  `cells[0]` — and the renderer, `capture` and the scroll keys all read through
  it. A second copy of that arithmetic drifts the first time the ring wraps.
  Likewise there is one cell walk, `rowText` in capture.go, under both
  `rowsText` (selection) and `viewText` (capture).

- **A scrollback row keeps the width it was printed at; nothing reflows.**
  `Screen.resize` keeps the ring deliberately: a resize happens every time the
  human reveals the panel, and history that evaporates on a window nudge is
  history nobody trusts. Reflowing is not an option either — magmux does not
  record which rows were soft-wrapped continuations, so re-wrapping would invent
  line breaks the child never wrote. The consequence is that every reader must
  bound its walk by `len(row)`: `renderPane` pads short rows with blanks rather
  than stopping early, because the renderer never clears and a short row would
  leave the previous frame standing to its right.

- **Scroll mode has no flag; it IS `screen.sbOff > 0`.** One piece of state
  cannot disagree with itself, so scrolling back to live is leaving the mode,
  the badge and the key-swallowing turn on and off together, and there is no
  `m.scrollPane` to go stale when focus moves or a pane closes. Entry is an
  ACTION (`Ctrl-G [` scrolls back a page) rather than a toggle, because a mode
  entered with an unchanged screen looks like a key that did nothing. Entry must
  stay deliberate: while the mode is on, `consumeScrollKey` swallows everything,
  and arrows / PageUp / PageDown / the wheel must keep reaching a full-screen
  TUI in every other case.

- **`setAltScreen` is anchored on `primaryScreen`, not on the current screen.**
  `doCSI` resolves `s := vt.node.screen`, so on the way OUT of the alt screen
  `s` IS the alt screen and its own `.altScreen` is nil — the old `else if
  s.altScreen != nil` guard was never true and a pane that entered the alt
  screen never came back. Same root cause in `Pane.resize`, which resized
  `p.screen.altScreen` and so left the primary at the old size for the whole
  life of a full-screen app. Both were invisible while magmux's main tenant was
  Claude Code, which enters the alt screen at startup and leaves it by exiting.

### Controller invariants

These are easy to re-break; each caused a filed bug or cost real debugging time.

- **Pane idleness has two independent sources, and they must be reconciled.**
  A pane learns it is idle from the terminal (OSC 9 notification, bracketed-paste
  cycle, window title, text-idle timeout → `Pane.inputReady`), and a controller
  learns it from the tool's own transcript. Neither is complete: the transcript's
  `stop_hook_summary` only exists when the user has a Stop hook configured, and
  the terminal heuristics don't know about turns. `applyTerminalIdle` merges
  them, ordering the two by `Pane.inputReadyAt` vs the controller's
  `lastApplyAt` so the fresher signal wins and the state cannot oscillate.
  The rule is that the live `snapshot` event and the shutdown `results` event
  must never disagree — `results` reads `inputReady`, so a controller that
  ignores it will contradict itself (issue #2).

- **`~/.claude/projects/<dir>` naming is an undocumented contract we don't own,
  and there is exactly ONE implementation of it.**
  Claude Code replaces **every** non-alphanumeric character with `-` (so `.`,
  `_` and spaces too, not just `/`), per UTF-16 CODE UNIT rather than per rune —
  so an emoji is a surrogate pair and becomes TWO dashes — and truncates at 200
  characters with a base36 hash suffix. That is
  `claudestate/claude.EncodeProjectDir`, extracted verbatim from the bundle
  and pinned against 20,019 generated vectors; `encodeProjectDir` in
  `mux/controller_claude.go` is a one-line call to it and **must stay one**. It had
  its own implementation until 2026-09-18 and that implementation was wrong in
  both of those ways, silently, because a wrong name is a directory that does
  not exist.

  The INPUT is the **launch** directory, never the live one. Feeding a correct
  encoder a session's live cwd resolves ~96% of sessions, and the 4% that miss
  land in a directory that EXISTS holding another session's transcripts — so the
  failure is "read the wrong session and believe it", not "file not found".
  magmux is exempt only because it spawns what it observes and still holds the
  value it passed to the child.

  Because Claude Code can change the encoding at any time, and because a pane's
  real cwd may differ from magmux's (`cd /foo && claude '...'`), the directory
  name is never the only way in: discovery falls back to scanning every project
  directory. Keep it that way — a wrong directory name otherwise strands the
  controller in `starting` silently and forever. The observation layer's own
  resolver does the same, and addresses the file by **session id**, which is
  what makes a wrong directory a miss rather than a wrong answer.

- **Every Claude decode in magmux goes through `claudestate/claude`, and H1
  holds it there.** The pane controller had its own encoder, its own turn
  parser, its own registry reader (`json:"waitingFor"` tags,
  `status == "waiting"`) and its own spelling of `.jsonl`, `stop_hook_summary`,
  the queue records and the attachments. It now reads `claude.DecodeLine`
  (through `decodeCtrlLine`, `mux/claude_line.go`, the controller's view of a
  typed `Line`: `CWD`, `Model`, the queue op with `AbsorbedMidTurn`, the
  queued-command attachment), `claude.ParseTurns`, `claude.EncodeProjectDir`,
  `claude.DecodeRecord` + `claude.IsRecordName` for the registry corroboration
  (its own bounded read, cadence cache and `<pid>.json`-then-scan order stay in
  mux; a torn file, a body of JSON `null`, or a wrong-typed `status` /
  `waitingFor` / `sessionId` is "not found", any other problem is ignored),
  `claude.MapRegistryStatus` for every status compare (`regStatusIs`) and
  `claude.LooksLikePermission`. A declared binding is located by
  `claude.LocateTranscript` — `DeclaredPath` for a declared file, `DeclaredID`'s
  by-id glob for a declared id, never a fallback, and an id in two project
  directories binds nothing. `Turn` / `ToolCall` are aliases of the library's
  `model.Turn` / `model.ToolCall`. `TestNoClaudeLiteralOutsideTheLibrary`
  (`mux/obsguard_test.go`, H1) scans every non-test file of `mux/`,
  `internal/obs/`, `obsview/`, `mcp/` and `client/` with the library's own
  `lint` detector, split by shape: a Claude-only literal (`sessionId`,
  `input needed`) in any decode position, a plain-word Claude VALUE (`busy`,
  `blocked`) in a compare or a case. `magmuxOwnWords` beside it lists the
  homograph sites that are magmux's own vocabulary, each with its reason, and
  fails when an entry goes stale. A plain-word Claude KEY used as an index is
  out of its reach (magmux's own JSON uses the same words) and the test says
  so. Tests are not scanned: they build Claude records as input on purpose.

- **A DECLARED binding is the only way a wrapper pane reads the right
  transcript, so it must never fall back.** A wrapper shows no prompt, so
  discovery takes the newest transcript in the cwd's project directory — and
  the child writes none until its first prompt is accepted, so at the first
  send every candidate is another session's, and `claimSession` cannot help:
  it is per magmux process and claudish runs one magmux per pane. With
  `bindID` set (`--session-id` / `--transcript`, `open_pane` `session_id` /
  `transcript`), `findActiveSession` calls `findNamedSession` and nothing else:
  an empty answer while the file is missing is honest, a foreign one is the
  bug. `declareSession` reserves the id from the moment the controller starts,
  so a discovering sibling in the SAME magmux cannot take `<id>.jsonl` before
  its owner claims it; the registry is read by the declared id, under the
  declared transcript's config directory (`configDirOfTranscript`), and a pid
  entry naming another session is discarded. `list` echoes `bound` so a
  caller can tell `named` from the `mtime` guess.
  `TestDeclaredPanesInOneCwdBindTheirOwnTranscripts` carries an undeclared
  control that must reproduce the false `dialog:permission`.

- **Controller idle state is one-way, so injected input must un-stick it.**
  `applyTerminalIdle` promotes a snapshot to `awaiting_input` and then refuses
  to touch it ("already settled"); only a new transcript entry moves it back
  to working. That is fine for a human typing — Claude Code writes the
  submitted prompt to its transcript immediately — but transcript discovery
  can lag or fail outright, and then a pilot's `send` would leave the state
  settled and the pilot would wait forever for a turn that had already begun.
  `sendToPane` therefore calls `InputNotifier.NotifyInput`, and the next
  `Poll` demotes a settled snapshot to working. The demotion is deliberately
  *not* sticky: if the tool ignores the instruction, the idle heuristics
  settle the pane again, so a dropped instruction surfaces as a suspiciously
  fast empty turn rather than a permanent "working". Both paths go through
  one helper, `notifyInput`, and WHEN differs: an ungated send calls it at
  admit, a gated send only inside its FIRST actual write, after the last
  readiness check that authorised it — so a gated send that writes nothing
  (`busy` at the gate or at the first key's re-ask, `bad_request` at admit)
  never announces a turn (`TestNotifyInputOnlyAfterGatePasses`,
  `TestFirstKeyNotReadyToDeadlineIsBusy`). A gated send that types and then
  ends `not_accepted`, or `busy` with `typed:true`, HAS called it. That is the
  one phantom turn left, it happens only on a failed delivery the reply
  already reports, and the non-sticky demotion settles it.

### Dynamic-pane invariants (`treeMu`, pane ids)

- **`m.allPanes` is an append-only slot table and `Pane.id` IS the index.**
  Nothing renumbers, ever: `close_pane` sets `p.closed` and keeps the slot
  forever. The socket protocol's only addressing mode is an integer, so a
  compacting slice would make `send` to pane 1 quietly reach a different
  session the first time anything closed — no error, no log. Every int → pane
  conversion goes through `paneByIDLocked` / `livePanesLocked`; a surviving raw
  subscript of `allPanes` writes tint, overlay or keystrokes into a detached
  pane. Enforce with `grep -n 'm\.allPanes\[' mux/*.go`, which must hit nothing
  outside `paneByIDLocked`.

- **`treeMu` guards the layout; `p.mu` still guards content.** `treeMu` covers
  `m.root`, `m.allPanes` (header, elements, each element's `id`/`closed`/
  `label`), `m.focused`, `m.statusText`, `m.rows`/`m.cols`, `m.autoRows`/
  `m.autoCols`, `m.manualRows`/`m.manualCols`, `m.closeAt`, the
  package-level `sel`, and every `Pane`'s STRUCTURAL fields (`splitType, y, x,
  h, w, ratio, child1, child2, parent`). Content fields (`screen, dirty, dead,
  tint, inputReady, …`) stay under `p.mu`. Lock order:

  ```
  treeMu -> p.mu -> hub.mu -> sub.mu
  treeMu -> cp.mu ;  treeMu -> claimedMu
  typing token -> treeMu -> p.mu        (gated sends only)
  ttyWatch.mu                           (a LEAF)
  ```

  The typing token (`Magmux.typingTokens`, one cap-1 channel per pane) is
  acquired holding nothing and is never acquired under any lock; `treeMu`
  (via `paneByID`) and `p.mu` (via `injectPTY`, `tailView`) may be taken while
  it is held. `ttyWatch.mu` is never held across the termios ioctl and never
  while taking another lock.

  **`hub.mu` and `sub.mu` (package `hub`) are LEAVES, and that is the whole of
  their rule.** `hub.mu` guards the op registry, the Sub set, the lane set and
  the shutdown flags; `sub.mu` guards one subscriber's queues. Neither is ever
  held across an `OpFunc`, a `Sink` call (a write to somebody's socket), a
  `Watcher` call or a plugin-host call, and no lock of magmux's is ever taken
  while either is held — `Hub.Call` copies the func out under `RLock` and calls
  it after the release, and `Hub.Session` hands the adapter back the Sub so the
  connect-time aggregate is built with no hub lock held. The single edge inside
  the package is `hub.mu -> sub.mu`. They replaced `sockClientsMu`, which was a
  leaf on the same terms and which one wedged subscriber could hold for 100ms
  per event per client.

  Three rules:
  1. **Never hold `treeMu` across blocking I/O** — `ptmx.Write`, `conn.Write`,
     `cmd.Start`, `os.Stdout.Write`, `controller.Poll`, execing `pbcopy`.
     Resolve the pointer under RLock, release, then do the I/O. **There is no
     exception**, and `controller.Poll` used to be documented as one: it is a
     transcript tail only *after* the transcript has been found, and until then
     it re-scans every directory under `~/.claude/projects` on every 250ms tick.
     `pollControllers` therefore snapshots the pane list under RLock and polls
     with the lock released.
  2. **`sync.RWMutex` is not reentrant.** A second `RLock` on one goroutine
     deadlocks if a writer queued between them, and the failure mode is a
     silent HANG, not a race report. Every function reachable from a site that
     already holds it needs a `…Locked()` twin — `allPanesDoneLocked` above
     all, because `renderLocked` holds RLock throughout.
     `TestConcurrentOpenCloseIsRaceFree` carries a goroutine-dump watchdog
     precisely because a bare test timeout names nothing.
  3. Never acquire `treeMu` while holding `p.mu`, `cp.mu`, `hub.mu`, `sub.mu`
     or `claimedMu`.

- **`renderLocked` builds a frame; `render` writes it.** The three slow things
  in a frame all live outside the lock, and each was a real stall:
  `controller.Poll` (filesystem, rule 1 above), the snapshot broadcast
  (`conn.Write` has a 100ms-per-client deadline, so one wedged subscriber
  stalls every writer), and the frame itself (`os.Stdout` on a full tty blocks
  for as long as it likes). `inputLoop` also reads `m.closeAt` under **RLock**
  and escalates to `Lock` only when the countdown is armed — it used to take
  the write lock once per keystroke to re-zero a zero value, and Go's RWMutex
  puts later readers behind a waiting writer, so that one keystroke cost the
  render loop a whole frame. Same reason `render` returns a `quit` flag instead
  of closing `m.quit` itself: closing it wakes the socket teardown, which
  broadcasts `results` and closes every subscriber, and a snapshot still queued
  at that moment is lost — which is exactly the final `awaiting_input` snapshot
  `-w` exists to deliver (issue #2). `TestRenderWritesTerminalWithTreeMuReleased`
  and `TestControllerPollRunsWithTreeMuReleased` pin this by measuring how long
  a `treeMu.Lock` waits while a deliberately slow writer/poll is in flight.

- **`waitForChild` is the only caller of `cmd.Wait`, so it runs for every
  child.** `readLoop` sets `p.dead` when the PTY closes, which looks like
  reaping and is not — the process entry survives until it is waited on, and
  `p.reaped` stays false, which is the flag that stops `reapPane`'s delayed
  `SIGKILL` landing on a pid the OS has since recycled. Only the PRESENTATION
  (the ✓ DONE / ✗ FAIL tombstone and the `exit` event) is grid mode's, and it
  is gated inside `waitForChild` on `p.gridMode`. `OpenPane`'s two unwind paths
  fork a child that is never published — no `wg.Add`, no `readLoop`, no waiter
  — so they go through `unwindPane`, which reaps AND waits.

- **A split allocates a FRESH internal node; the leaf is never converted.** The
  leaf owns `screen`, `ptmx`, `cmd` and `vt.node == p`, and is pointed at from
  outside the tree by `ClaudeCodeController.pane`, `ControlPanel.pane`,
  `sel.pane` and `m.claimedSessions`. Converting it in place strands all of
  them: the pane still paints and never updates again.

- **`close_pane` must release the transcript claim.** `m.claimedSessions` maps
  transcript → `*Pane` and is cleaned nowhere else; a stranded entry leaves the
  next pane in the same project stuck in `starting` silently and forever.

- **Three states, not two: `dead` ≠ `closed` ≠ `hidden`.** `dead` = the process
  is gone but the pane is still on screen with its ✓ DONE / ✗ FAIL overlay — a
  self-exit never auto-collapses, because in grid mode the finished grid IS the
  report. `closed` = the pane is gone and its id slot is a tombstone; it is
  permanent. `hidden` = the pane is **alive and complete** — every byte of its
  history, its id, its entry in `results` — and merely not spliced into the
  tree, so it occupies no columns and the other panes reflow over it. Only the
  control panel is ever hidden (`Ctrl-G p`), and it starts that way unless `-c`
  asked otherwise.

  The distinction has teeth in three places. (1) Hiding must never set
  `closed`: a tombstone cannot be undone, and `Ctrl-G p` would be a one-way
  door that silently destroyed the ledger. (2) `results` must keep saying
  `state:"panel"` for a hidden panel — hidden is a fact about magmux's chrome,
  not about a session, so it rides as its own `hidden` field;
  `test/ui/case3.ts` asserts the state. (3) Every loop that reads GEOMETRY or
  PAINTS must skip `p.hidden`, because a hidden pane keeps the y/x/h/w it had
  when it left the tree: `largestLiveLeafLocked` and `resolveSplitTargetLocked`
  would nominate it as a split target and land an agent's `open_pane` in a
  subtree nothing paints, the render sweep would order a full repaint every
  second for a pane nobody can see, and `focusNext` would park the keyboard on
  it. `allPanesDone` and `buildPaneResults` deliberately do NOT skip it — the
  first already skips `isControl`, and the second is the whole point.

- **Hiding the panel is `removeLeafLocked`; showing it is `splitNodeLocked`
  against a REMEMBERED anchor.** `removeLeafLocked` collapses the panel's
  parent into its sibling and hands the sibling the parent's exact geometry, so
  the inverse is to split that same sibling again with the same type, ratio and
  side. `m.panelAnchor` is therefore the sibling — a POINTER, because the
  sibling is usually an internal node and internal nodes have no id — and
  `showPanelLocked` re-verifies it is still reachable from `m.root`
  (`nodeInTreeLocked`) before using it, falling back to the root when an agent
  closed the pane underneath it. Anchoring to the root unconditionally would
  look right for one or two panes and put the panel in the wrong place for
  four, where the builders nest it inside the right-hand column.
  `panelFirst` is stated as a negative so the zero value (child2, the
  right-hand column) is what every layout builder produces.

- **A refused show must refuse, not clamp.** `reshapeChildren` clamps at zero
  rather than going negative, so showing the panel on a terminal too narrow for
  two usable halves would not crash — it would produce a panel with no columns
  in it, and the session would have lost the space for nothing. `splitFits`
  uses the same floor and the same arithmetic as `OpenPane`, deliberately:
  "usable" cannot mean one thing for an agent's `open_pane` and another for the
  panel. The refusal is said in the status bar (`chromeNote`), because a
  keystroke that appears to do nothing is indistinguishable from a broken one.

- **`--no-idle-done` withdraws a CLAIM, it does not change an OBSERVATION.**
  `inputReady` is still set, and `snapshot` / `results` / the controller state a
  pilot waits on are byte-identical with the flag on. What it suppresses is
  magmux asserting the session finished: the ✓ DONE overlay and green tint (both
  copies — `renderLocked`'s sweep and `applyControllerSnapshot`'s), the grid
  counter's `done` column, and `-w`, which then waits for the process to exit.
  Touching `inputReady` itself would break the rule that the live snapshot and
  the shutdown `results` can never disagree, for the sake of a display flag.
  Input is deliberately NOT on the list: a keystroke reaches an idle pane with
  or without the flag, which is why the flag is a comfort and not the fix for
  issue #333. The flag reaches `-w` as a PARAMETER of `paneDoneLocked`, never
  as a second predicate beside it: "done" having two definitions is the defect
  that function exists to close, and re-opening it here would put the
  exit-status proof on one path and not the other.

- **Chrome flags are stated as NEGATIVES (`hideStatus`, `noIdleDone`, `hidden`,
  `panelFirst`).** Every unit test builds a `Magmux` as a struct literal, so
  the zero value has to be the behaviour that predates the flag — a status row
  reserved by `buildGrid`, a panel on the right. `statusRowsLocked` is the one
  place the row is counted, and `reflowLocked` is the one place the tree is
  resized to the terminal; both toggles and SIGWINCH go through them, which is
  what stops the three copies of `statusH := 1` drifting apart.

- **Showing the panel must not steal focus; hiding it must not strand focus.**
  A human is typing into their agent, and revealing an instrument that takes
  the keyboard mid-sentence is worse than not having the instrument — the same
  reason `main()` deliberately moves focus off the panel at startup. The
  reverse case is not symmetric: focus left on a hidden pane sends every
  keystroke somewhere nobody can see, so `hidePanelLocked` moves it to
  `firstLiveLeaf`, which prefers a real session.

- **`reshapeChildren` clamps.** `w2 = p.w - w1 - 1` has no natural floor;
  three splits deep on 80 columns, or one SIGWINCH shrinking a tree that was
  legal when built, goes negative. Clamp there, not in `OpenPane` — creation is
  not the only moment geometry changes.

- **CREATION refuses; RESHAPE clamps. `buildGrid`/`buildColumn` are creation.**
  `buildColumn`'s `botH := h - topH - 1` and `buildGrid`'s
  `w2 := m.cols - w1 - 1` had no floor either, and at the headless 80×24 that
  is reachable from the command line: ~32 `-e` panes give a zero-height pane
  and ~64 a negative one. A zero-row `Screen` **captures as empty**, so a
  scenario reports no output rather than an error — the same
  misattributed-diagnostics shape as the exit-status race below. The floor is
  `minPaneRows`/`minPaneCols`, the SAME constants `OpenPane` and `splitFits`
  use and **no second copy**: "usable" cannot mean one thing for an agent's
  `open_pane`, another for `Ctrl-G p`, and a third for `-e`. The refusal
  happens before `newPaneFor`, so no child is spawned for a layout already
  known to be impossible, and `errPanesDontFit` names the count AND the
  geometry, because "no room" without either does not tell a caller whether to
  drop a pane or find a bigger window. `buildLayout` (the bare `magmux`
  layout) stays exempt: magmux chose that pane count itself, so there is no
  caller to have made a mistake. Practical consequence, and it is a real
  behaviour change for interactive users: **13+ `-e` panes on 80×24, and 2+ on
  a 40-column terminal, now exit 1 with a message.** The count that fits is
  whatever `topH := h*topN/len(cmds)` produces, so the tests assert the
  PROPERTY — *`buildGrid` either errors, or every leaf is at least 3×20* — and
  never a table of thresholds.

- **`layoutSpec` exists because the base case cannot name what the caller
  asked for.** `buildColumn`'s `len(cmds)==1` branch knows only its own
  one-element slice and its own box, so left to itself it reports "cannot lay
  out 1 panes in 40x1" for a 40-pane request — true of the recursion, useless
  to the human. The count and the terminal ride down from `buildGrid`.

### Size invariants (`resize`, manual mode)

- **The size is four facts and one decision.** `autoRows/autoCols` is what
  magmux picks when nobody asked (the tty in `init()` and on SIGWINCH, or
  `headlessSize()`); `manualRows/manualCols` is what a client asked for through
  `resize` (0 = nobody); `rows/cols` is the VIRTUAL screen the layout, clients
  and `capabilities` see. `screenSizeLocked` is the ONE place it is decided
  (manual, else auto, else unchanged), `applySizeLocked` the ONE writer of
  `m.rows/m.cols` after `init()`, and `reflowLocked` the one place the tree is
  resized. `grep -n 'm\.rows *=\|m\.cols *=\|m\.rows, m\.cols *=' mux/*.go`
  must hit `init()` (twice) and `applySizeLocked` and nothing else. All six ints
  are `treeMu`'s. Zero `auto*`/`manual*` is every struct-literal test, and then
  `applySizeLocked` is exactly `reflowLocked`.
- **SIGWINCH writes `auto*` and NEVER `manual*`.** `setAutoSize` is the whole
  SIGWINCH body. Manual mode ends only at `{"auto":true}` or `Ctrl-G r`, never on
  a timer, never on a window change. A client's size surviving the human's
  window is the point of the mode.
- **`Pane.resize` is never a no-op**: it rebuilds every Screen, forces a
  keyframe and calls `SetWinSize`. So the op compares BEFORE `applySizeLocked`,
  and a same-size request answers `changed:false` having touched nothing. It
  still pins manual mode, so `manual` in the reply has one meaning.
  `TestResizeKeyframeOverWatch` fences it on the real stream.
- **REFUSE, never roll back.** `Screen.resize` destroys the cells that do not
  fit and there is no undo, so every refusal is decided before any Pane is
  touched: `checkScreenSize` (the ONE bound, also `headlessSize`'s), the tty
  bound, then a dry run (`planLayoutLocked` over `splitBoxes`, the arithmetic
  `reshapeChildren` uses, no second copy) through `treeFitsLocked`. All of it
  runs under the same `treeMu.Lock` as the apply, so nothing can slip between
  them. `TestRefusedResizeLeavesTreeByteIdentical` pins every code against
  `treeFingerprint`, `frameGen` included. The op REFUSES; SIGWINCH and the auto
  release CLAMP (CREATION refuses, RESHAPE clamps). Refusing a release would
  trap a human in a mode they cannot leave.
- **Which leaves are checked**: every leaf reachable from `m.root` that is not
  `isControl`. Hidden panes are not in the tree, so their stale geometry is
  never consulted. Dead panes are checked: they are on screen. The visible panel
  is chrome, clamped as on SIGWINCH. The pane form exists only when the session
  leaf IS the root. With two sessions, or with the panel visible, the pane's
  size does not decide the screen's, so it is `bad_request`.
- **`pty.SetWinSize` stays under `treeMu`.** `TIOCSWINSZ` does not block on a
  peer or a buffer, so it is not a rule-1 violation. Moving it after the unlock
  would let a concurrent op / SIGWINCH / Ctrl-G r deliver their winsizes in the
  opposite order to their `Screen.resize`s, leaving a child believing a size its
  screen is not.
- **The renderer-clipping seam is two sites.** Until the renderer can clip, an
  interactive manual size may not exceed the terminal (refused `too_large` at
  request time), and `screenSizeLocked` CLIPS it to `auto*` while a later window
  is smaller, leaving `manual*` intact so it returns when the window grows.
  Headless does neither. Renderer clipping deletes both. `clearNext`
  (atomic: `renderLocked` holds only RLock) makes the next full frame clear the
  terminal after a shrink, because the renderer otherwise never clears.
- **The panel row is run level (-1).** A resize touches the session, not a pane.
  A route would make `targetPane` see a pane the controller never opened.
  `Ctrl-G r` is a local key and files no row.
- **MCP does not reach it.** `mcp/rc.go` skips built-in ops. A `resize` tool
  would be hand-written in `mcp/mcp_tools.go`.

### Headless invariants (`--headless`, and stdin that is not a tty)

- **`headless` is written in `init()` and nowhere else, and only ever set.**
  `--headless` forces it on the struct literal; `init()` also turns it on when
  `!term.IsTerminal(m.stdinFile().Fd())`, which is what makes
  `magmux -w -e CMD < /dev/null` work with no flag (it used to exit 1 with
  "raw mode: operation not supported by device"). Resolving it in `init()`
  rather than `main()` is what makes the mode reachable from a test that never
  spawns a process: `&Magmux{stdin: pipeReader}` + `init()` degrades. It is
  stated as a POSITIVE that is FALSE by default for the same reason
  `hideStatus`/`panelFirst` are negatives — every unit test builds a `Magmux`
  as a struct literal, so the zero value must be today's behaviour, and an
  `interactive bool` would invert that and silently make every literal
  headless.

- **`renderLoop` MUST keep running headless. Only `writeTerm` is suppressed.**
  Not starting the render loop is the obvious fix and it is the wrong one: it
  kills `pollControllers`, the snapshot broadcast and `-w`'s auto-exit at once
  — `renderLocked` is where `quit` is computed. The frame is BUILT and thrown
  away. `writeTerm` is the single funnel and the guard is unconditional,
  including when `m.out` is set: "headless" means "emits no frame", one rule.
  Guarding the callee rather than `render()`'s `if out != ""` is deliberate, so
  a future caller cannot bypass it.

- **Zero bytes on stdout is closed by ENUMERATION, not by assertion.** There
  are exactly four writers in the core (the files split from `mux/main.go`) and
  the fourth is unreachable: the alt-screen sequence in `init()` (inside the
  tty branch) and `restore()`'s disable sequence (early return), both in
  `mux/mux.go`; `writeTerm` (early return) in `mux/render.go`; and
  `putClipboard`'s OSC 52 in `mux/selection.go` — reached only from `parseSGRMouse` ← `tryParseEscape`
  ← `inputLoop`, which does not run headless. **It gets no guard on purpose**:
  one would imply the path is live and invite someone to make it so. The fifth
  site is not on stdout at all — `detectThemeColor` writes its OSC 11 query to
  **FD 0**, which `!term.IsTerminal(fd)` does NOT cover under a `--headless`
  forced from a real tty, so `initTheme`'s guard carries `m.headless ||`
  explicitly. `initTheme` itself still runs: `--theme`, `MAGMUX_THEME`,
  `TERM_THEME` and `COLORFGBG` still choose a palette (in that order, first
  answer wins, `auto` is no opinion at every level), and the palette is what
  children are told about the background. The guard is hoisted OUT of the
  probe closure: a skipped probe is a nil callback to `resolveTheme`, which is
  what lets the walk reach `COLORFGBG` headless instead of stopping at dark.
  `TERM_THEME` and `COLORFGBG` are read through `themeEnv` with `os.Getenv`
  only — no file is ever opened for them.

- **A child is TOLD the resolved theme, as `MAGMUX_THEME=light|dark`.** A TUI
  does not need it: it queries OSC 11 and `answerColorQuery` replies from the
  same resolution. A child that is not a TUI cannot ask, and `pilot/pilot.ts`
  is the case that proved it — a plain script writing ANSI, which hardcoded one
  background's palette (`text` was `rgb(205,214,244)`, a near-white lavender)
  and drew every body line illegibly on the other. The export is appended
  AFTER `os.Environ()` and `os/exec` keeps the last occurrence of a duplicated
  key, so magmux's own resolution beats a `MAGMUX_THEME` inherited from the
  shell — otherwise `--theme light` under a dark shell tells every child the
  opposite of what magmux is drawing. `cfg.Env` still goes last and still
  overrides. A NESTED magmux inherits it, and `MAGMUX_THEME` sits second in
  the chain, above the probe: the inner magmux is looking at a PTY, so the
  outer one's reading is better evidence than anything it can probe.
  `TestChildIsToldTheResolvedTheme` pins all four cases.

- **Headless blocks on `<-mux.quit`, never on `inputLoop`.** `inputLoop`'s
  stdin goroutine closes `stdinCh` on the first read error, and `/dev/null` is
  EOF on the first read — so `inputLoop` would return in microseconds, `main`
  would fall through to `waitSocketShutdown`, and a `-w` run would exit before
  a single pane had produced output.

- **`-w` needs a SESSION, and the two shapes where it never fires are
  documented rather than fixed.** `allPanesDoneLocked` ends `return sessions > 0`
  after skipping `p.isControl`, so `magmux --headless -w` with no `-e`/`-g`
  (`gridMode` false) and `magmux --headless -w -c` with no `-e` (`sessions == 0`)
  both run until signalled. There is no `quit` socket verb. That is a
  legitimate mode — a controller-driven session should not exit on its own —
  but it is indistinguishable from a hang, so it is in `--help` and in the
  README, and `kill -TERM` is the way out.

- **`handleSIGWINCH` returns before `signal.Notify` headless.** A pipe-stdin
  process is never sent SIGWINCH, but a FORCED `--headless` on a real tty can
  be, and it is still ignored on purpose: headless geometry is synthetic and
  stable, and reflowing panes under a controller because a human dragged a
  window is a surprise nobody asked for.

- **Geometry is `COLUMNS`/`LINES`, else 80×24, and the bounds are not
  paranoia.** `newScreen(h, w)` allocates `h*w` Cells, so `COLUMNS=99999999` is
  an OOM with a stack trace instead of an error, and `COLUMNS=0` gives every
  pane a zero-width screen whose every capture is empty with no error anywhere.
  Both arrive from the environment, the input class nobody validates. Reading
  them first has a deliberate consequence: magmux exports exactly those two to
  its own children, so a headless magmux started INSIDE a magmux pane inherits
  that pane's size. That is the right answer and it is surprising, hence tested.

- **The pty positive control is mandatory and is not optional scaffolding.**
  If auto-degrade ever misfires, every end-to-end test in this repo keeps
  passing against a magmux that never paints a byte — they all assert on the
  socket. `TestPTYRunStillPaintsStdout` is the one test that fails. It must
  keep DRAINING the pty master for the whole run, too: stopping once the
  assertion is satisfied fills the pty buffer, blocks magmux in
  `os.Stdout.WriteString`, and SIGTERM cannot then get it past `restore()`.

### The `-w` exit-status race (`dead` ≠ `reaped`)

- **`p.dead` has two independent writers and only ONE of them knows the exit
  status.** `readLoop` sets `dead` alone when the PTY closes; `reapChild` sets
  `dead`, `reaped` and `exitCode` under a SINGLE `p.mu` acquisition when
  `cmd.Wait` returns, on a different goroutine. `-w`'s gate used to test
  `!p.dead && !p.inputReady`, which `readLoop`'s write satisfies on its own —
  so `magmux -w -e 'exit 7'` could broadcast `{"state":"completed","exitCode":0}`
  and close every subscriber before the real status existed anywhere. A run
  that FAILED, recorded as having PASSED. Headless is what makes it critical:
  there is no ✗ FAIL tombstone and no human, so `results` is the only report.

- **`paneDoneLocked` is the ONE definition of "finished", and `reaped` gates
  the DEAD branch only.** `inputReady` still counts on its own, or `-w` would
  never fire for a Claude Code pane — an idle agent never exits, it finished
  its TURN. The fix is read-side ONLY: `reaped == true` already IMPLIES
  `exitCode` is final, because of that single-lock write, so nothing about
  `waitForChild` or the write ordering changes.

- **`Pane.deadAt`'s zero value is what makes the fix safe.** `time.Since(zero
  time)` is centuries, so `reapGrace` expires instantly and every existing
  `Pane{dead:true}` literal is still "done", exactly as today. A test that
  wants to exercise the race must set `deadAt: time.Now()` explicitly. Both
  writers stamp it under `p.mu` guarded by `IsZero()`, so it is the moment the
  pane FIRST went dead and neither writer can move it. `reapGrace` (2s) bounds
  the wait so a `cmd.Wait` that never returns — a SIGSTOPped child, or a
  grandchild holding the PTY — cannot convert "wrong answer" into "no answer",
  which would be a worse trade. A pane with `p.cmd == nil` is done immediately:
  `reapChild` returns early on one, so `reaped` never becomes true.

- **`buildPaneResultsLocked` needs the same honesty, separately.** Even with
  `-w` fixed, the connect-time aggregate can still be built in the window
  between the PTY closing and `cmd.Wait` returning. `p.dead && !p.reaped &&
  p.cmd != nil` reports `"running"` — the state it had an instant ago — rather
  than inventing a success. `exitCode` and `dead` keep their keys: removing one
  is a schema change, and a consumer keying on `state` never reads `exitCode`
  for a `running` pane.

### Controlled-session invariants

- **"Done" answers two different questions, and `dead` is the answer to only
  one of them.** For `-w` and auto-exit, done means "nothing left to wait for",
  and `allPanesDone` asks `paneDoneLocked` — the one definition, where an idle
  turn counts unless `--no-idle-done` withdrew the claim, and a DEAD pane counts
  only once `reaped` proves its exit status. For anything that decides
  whether a KEY reaches a child, done means "there is nothing to type into",
  which is `allPanesDead` — a pane that is merely idle is a live agent between
  turns, blocked on a read. Three sites take the second predicate:
  `writePTY`'s grid guard, `inputLoop`'s bare-key quit branch, and
  `keyHintLocked`. All three used the first, and together they made an attached
  session read-only the moment its agent went quiet (issue #333): the input
  loop swallowed every plain key because ONE idle pane satisfied
  `allPanesDone`, `writePTY` would have dropped it anyway, and the chord hints
  blanked so the bar denied the keyboard existed. A program could steer the
  pane over the socket the whole time. Keep the two predicates apart, and keep
  the bar's advertised quit key on the same predicate as the input loop —
  telling a person to press `q` at a live agent puts a stray `q` in its prompt.

- **`send` and a keystroke are the same act, so they share
  `clearCompletionLocked`.** `injectPTY` and `writePTY` refuse the same thing
  (a pane with no live child) and clear the same completion state — `tint`,
  overlay, `inputReady`, `inputSignal`, `hadTextOutput`, and both idle clocks
  (`lastTextAt`, `titleIdleAt`). They drifted once: `writePTY` left the clocks
  standing, so the text-idle sweep re-fired on output that was already on
  screen and re-settled the pane a frame later. `hadTextOutput = false` is the
  load-bearing half, because `renderLocked`'s 5s rule needs NEW output before
  it can call the pane idle again. The one thing that must never take either
  path is magmux answering a child's own query — see `replyLocked`.

- **The panel's two directions come from different places, and must stay that
  way.** `▶ OUT` rows are recorded from the pilot's own `send`; `◀ IN` rows are
  recorded only from `pollControllers`, i.e. from what magmux itself observed
  the pane do. A pilot can therefore never fabricate a completion, and the
  panel can show the session disagreeing with what the pilot believes it
  asked for. Relatedly, an IN row only counts when an instruction is
  outstanding (`sent > observed`) — a session is idle from the moment it
  boots, and counting that as a completed turn showed `done 1` against zero
  instructions and drove the progress meter on a run that had not started.

- **`-c` means "start the panel VISIBLE", not "add a panel".** Every session
  gets a panel now; the flag only chooses whether it is on screen at boot. That
  is what keeps `task pilot:demo`, `task mcp:demo`, `test/ui/case3.ts` and
  `case4.ts` looking exactly as they did — they all pass `-c`. The two paths
  build it differently on purpose: `-c` appends a `PaneConfig{Control:true}` to
  the layout builders, exactly as before, so the visible layout is unchanged
  byte for byte; without `-c`, `installHiddenPanel` builds the session layout
  untouched and adds the panel to the id table afterwards, so a hidden-panel
  magmux is byte-identical to one with no panel at all. Handing the builders an
  extra command instead would change the shape they build —
  `buildLayout`'s 3+ branch only ever builds three panes and would drop it
  silently. The visible consequence is that the panel now holds an id in every
  session, so the first pane an agent opens is no longer necessarily 1; ids
  were always documented as sparse and never to be assumed, and
  `TestOpenPaneOverSocket` now asks for the next free slot rather than
  hardcoding it.

- **The control pane has no process, so every "every pane" loop must skip it.**
  It is never dead and never goes idle, so `allPanesDone` counting it means
  `-w` can never fire; `startReadLoops` and `waitForChild` would dereference a
  nil PTY and nil `cmd`. It also has no child to redraw it on SIGWINCH, so the
  resize path must repaint it explicitly or it comes back blank.

### Input-gate invariants (`mux/inputgate*.go`, `mux/controller_claude_input.go`)

Why the gate exists, in one paragraph: Claude Code draws its box ~1 s after
spawn and then resets its terminal (cooked→raw, 100–400 ms) once or twice while
it loads — under a full plugin load ~2.5 s after spawn, sometimes after the box
is up. A prompt typed into that window was lost, or left unsubmitted, and `send`
said ok because the bytes reached the PTY. Vim editor mode made it
unrecoverable: the box boots in INSERT, and the Enter that rescues a stuck box
in normal mode does nothing there. claudish lost 4 of 6 slot launches to it.

- **`inputGateOf` is THE predicate, and a pane is gated only when BOTH halves
  hold.** Its controller implements `InputGate` AND its write-once `gateBasis`
  is `declared` (`--controller claude-code`, `open_pane controller:"claude-code"`)
  or `direct` (the lexer found exactly one command-position `claude` word whose
  BASENAME is `claude` — a `$TMPDIR` of `/private/tmp/claude-501` makes no pane
  direct — and the invocation shows an input box: not print mode, not
  `--version`/`--help`, and not a subcommand as the FIRST argument with no
  option before it (`claude mcp list`, `claude update`). A subcommand word
  anywhere later is NOT recognised, on purpose (review r3 H2): Claude's options
  take zero, one, several (`--add-dir <directories...>`) or an optional value
  (`--resume [value]`), so `claude --name doctor` is an interactive session
  NAMED doctor and only an arity table magmux does not own could tell it from
  `claude --settings x mcp list`. Doubt lands on DIRECT — gated and rewritten —
  because a send to a pane that really has no box just answers busy, while
  ungating an interactive session loses the override and the gate.
  `noInputBox`; a non-direct invocation is not rewritten either.
  `TestClaudeLaunchOf`, `TestSubcommandOnlyAsFirstArgument`,
  `TestTmpdirClaudeIsObservedNotGated`). A loose substring match attaches a controller for OBSERVATION and
  is never gated, because magmux cannot know what such a pane runs; a plugin's
  pane is never gated. Every gate decision, the `list`/`results` `input` key and
  `Snapshot.Input.Gated` go through it, so "gated" cannot mean one thing for a
  send and another for the published view. `gateBasis` and `p.controller` are
  set before publication (`attachControllers` runs before `markLayoutReady`;
  `OpenPane` attaches while the pane is private), so no send can reach a gated
  pane before its gate exists. `TestOnePredicate`, `TestGateDecision`.

- **Three classes, and keys alone never gate.** KEYS (no text, no paste, no
  submit — printable keys included) is ungated, so `{"keys":["2"],"enter":false}`
  answers a numbered dialog deliberately; TYPE (text or paste, no submit) and
  SUBMIT are gated. On a gated pane the **Enter-position rule** runs in
  `classifySend` before any OUT row: Enter only as the LAST key, never a final
  Enter key plus `enter:true`, and an unknown key name refused — all
  `bad_request` with nothing written, because a send that half-ran cannot be
  verified. A trailing Enter key is then NORMALISED onto `enter`, so it takes
  exactly the `enter:true` path. **The dialog-Enter rule** follows: a SUBMIT
  into a dialog is refused `busy`/`dialog:<kind>`, because Enter on a
  permission dialog is option 1, "Yes". The socket's `enter` defaults to true,
  so `{"keys":["2"]}` IS a submit on a gated pane, and that is documented, not
  softened. `noGate` skips all of it. `TestEnterNotFinalIsBadRequest`,
  `TestTrailingEnterKeyIsTheSubmit`, `TestKeysOnlySendIsNotGated`,
  `TestSubmitIntoDialogRefused`.

- **The only `\r` a gated send writes is its final, verified Enter.**
  `classifySend` (`gatedText`) rewrites `\r` and `\r\n` inside `text` to `\n`
  in EVERY mode, before admit: raw, auto mode wrote `"fix A\rthen B"` in one
  write, the embedded Return submitted `fix A` unchecked, and the reply then
  said nothing had been submitted. Normalised, multi-line auto text takes the
  bracketed path and rule i; typed mode already mapped every spelling to one
  ctrl-j; inside a bracketed paste a CR was a newline anyway. Every other
  control rune but tab is `bad_request` (ctrl-c, Escape, DEL are edits the box
  check cannot account for). The OUT row and event carry the text AS IT
  ARRIVED; the delivery types the normalised one. Ungated is untouched.
  `TestGatedCarriageReturnTakesTheNewlinePath`,
  `TestGatedTextControlRuneIsBadRequest`, `TestUngatedCarriageReturnIsUntouched`.

- **Bash mode: a leading `!` is a MODE SWITCH, not text.** Measured on 2.1.301
  (`s7-bashmode`): a `!` typed into an empty box is consumed and replaces the
  `❯` glyph (`!` + NBSP in the box, `! ` in history). `promptRowStart` accepts
  both glyphs and reports which (`BoxShell`, `promptEntry.Shell`); `judgeBox`
  compares a shell box with `Exact` minus its leading `!`, and refuses a shell
  box the send did not switch into (submitting it would run a shell command);
  `matches` takes a shell entry only for a shell send and a `❯` entry only for
  any other. The `!` is also dropped from the SENT text every acceptance key is
  computed from (`sentOf`), so a long bash-mode command that collapses to a
  paste token is confirmed by its expanded `! cmd` entry (review r3 L1).
  `TestBashModeSendVerifiedAndAccepted`, `TestBashModeMismatchStillRefused`,
  `TestShellEntryMatchesOnlyAShellSend`, `TestBashModeCollapsedPasteIsConfirmed`.

- **The placeholder is recognised by the faint attribute, or by the CURSOR
  plus its shape, and the second only when the cursor is known.** Under
  NO_COLOR (2.1.334, `s8-nocolor`) Claude draws `Try "…"` with no SGR, so the
  faint filter keeps it. `tailView` carries the cursor (`viewCursor`) from the
  same `p.mu` read as the rows; it is unknown when the cursor is hidden
  (DECTCEM, Claude hides it mid-frame) or outside the tail. `placeholderAt`
  empties the box only for the conjunction: cursor known, on the `❯`/`!` row
  at the text's first column, a one-row box, and text exactly `Try "…"` or
  `Press up to edit queued messages`. `parseClaudeScreen(rows, cols)` is the
  cursor-UNKNOWN entry and reads such a placeholder as text; the two
  production readers (readiness and `InputAccepted`) use `parseClaudeView`.
  Typed text of exactly a placeholder's shape with the cursor moved Home is
  indistinguishable and reads EMPTY; that fails safe, because the verify then
  sees old + new text and withholds Enter. `TestNoColorPlaceholderIsAnEmptyBox`,
  `TestNoColorTypedTextIsStillText`, `TestNoColorPlaceholderShapeWithTheCursorHome`,
  `TestCursorKnownChangesNoColourCapture`, `TestPlaceholderNeedsEveryCondition`.
  **A third form needs no cursor: Claude's FAKE cursor** (2.1.334,
  `s9-fakecursor`, `s10-fakecursor-typed`). Unless told to use the terminal's
  cursor (`CLAUDE_CODE_ACCESSIBILITY`, the fullscreen TUI,
  `CLAUDE_CODE_NATIVE_CURSOR`, or a server flag), Claude hides it for good and
  draws its own as an INVERSE cell, which over an empty box is the
  placeholder's first rune: `T` inverse, `ry "…"` faint. The faint filter kept
  the `T`, and the hidden cursor rules `placeholderAt` out, so the box read
  `T` and every send was `box_not_empty` (a fresh `HOME` hit it 3 of 3).
  `rowWalk` records `Inverse` beside `Faint` (same length, trimmed together,
  dimOnly walk only; the frame encoder is unchanged), and
  `fakeCursorPlaceholder` empties a ONE-row box whose first rune after the
  glyph is inverse and not a space and whose every other non-space rune is
  faint, with at least one. Typed text fails it wherever the fake cursor sits:
  after the text it is a trailing inverse space, at or inside the text the
  runes around it are not faint (`typed-placeholder-shape-cursor-home` is the
  control). Faint text with no inverse first rune is the faint filter's case,
  unchanged. The faint text's SHAPE is not checked, on purpose: the suggested
  next prompt (s6) is arbitrary faint text under the same cursor. So ONE typed
  rune with the cursor on it and faint text after it reads EMPTY; it fails
  safe (the verify withholds Enter), like placeholderAt's ambiguous screen,
  and the rule table pins it. `TestFakeCursorPlaceholderIsAnEmptyBox`,
  `TestFakeCursorTypedTextIsStillText`, `TestFakeCursorTypedTextIsStillRefused`,
  `TestNativeCursorPlaceholdersStillAccepted`, `TestFakeCursorPlaceholderRule`.

- **`send`'s Budget hook is a pure lookup.** It runs before the op on every
  transport, so a pane-less send resolves its pane with `peekTargetPane` (no
  refusal note); the op's own `targetPane` files the one refusal.
  `TestSendBudgetHasNoSideEffect`.

- **Dismissal presses Escape and NOTHING else.** `dismissDialogs` writes `0x1b`
  only when the controller reports `Dismissable` — permission and question
  (with their `Esc to cancel` hint) and plan (measured, no hint:
  `dismissableWithoutHint`) — at most 3 per send, ≥ 400 ms apart, inside the
  readiness deadline. A boot dialog is never dismissable (Escape on the trust
  prompt EXITS Claude), and NEITHER is the `select` catch-all: the boot dialogs
  carry its very footer, so a trust prompt a later Claude rewords falls through
  to `select`, and only NAMED, measured dialogs may be Escaped. A working turn
  always shows the box, so Escape can never interrupt one. The Escape is a
  write, so it is pressed only while the delivery HOLDS the typing token —
  `waitReady` writes nothing and returns when a dismissal is due, and the
  post-token re-ask presses it — so it can never land between another
  delivery's chunks. Approving anything is not a mode magmux has. Escapes do
  not set `typed`. `TestDismissPressesOnlyEscape`, `TestNoDismissOnBootDialog`,
  `TestDismissCountIsPerSend`, `TestSelectDialogIsNotDismissable`,
  `TestDismissWaitsForTypingToken`.

- **Acceptance is two steps, and a submit needs both.** (1) No Enter without a
  VERIFIED box: the settle wait (`settleBox`) must find `exact` (the `inputKey`
  of the box equals what was typed), `paste_token` (a NEW `[Pasted text #N` above
  the post-token `MaxPaste`) or, when the content is unknowable from the
  request, `non_empty`; anything else is `not_accepted` with Enter withheld.
  (2) No ok without EVIDENCE ATTRIBUTABLE TO THIS SEND: a NEW `❯` history entry
  carrying the verified content after the verify's own entries, uniquely
  placed, or a transcript prompt record equal to it and SUBMITTED after the
  verify. When attribution is ambiguous the
  answer is `unconfirmed`, never ok. An emptied box is NEVER evidence — the measured
  loss looks exactly like a submit — and neither is the pane going
  working/awaiting (NotifyInput manufactures that transition). The baseline is
  taken from the SAME read that verified the box, so nothing can happen between
  them. `inputKey` is the ONE normaliser (whitespace and wrap removed, bounded
  after removal), so a box that wrapped the prompt over nine rows and the
  unwrapped text that was sent compare equal; a second normaliser would drift
  the first time Claude rewraps. Its one other mode, `renderedKey`, also folds
  '`', '*' and '~' and is used ONLY to match a HISTORY entry against the
  verified/sent text, because Claude renders markdown in history but shows it
  raw in the box (research F10: claudish's backticked launch line was taken 5/5
  and reported `unconfirmed`) — the box verify, the InBox check and the
  transcript (raw text) stay on `inputKey`. `TestMarkdownPromptAccepted`,
  `TestMarkdownFoldDoesNotWidenToOtherWords`, `TestBoxShowsMarkdownRaw`.
  `InputAccepted` checks Taken BEFORE InBox: a screen can show the submitted
  entry and a stale box frame at once, and Taken is the truth. Up to three 2 s
  windows, at most one guarded re-sent Enter (re-verified first).
  `TestAcceptNeverOkWithoutEvidence`, `TestLostMidTurnSendWithMatchingProseIsUnconfirmed`,
  `TestSharedPrefixSecondSendNeedsItsOwnEntry`,
  `TestLostIdenticalResendDuringToolCallIsUnconfirmed`, `TestTakenBeatsInBox`,
  `TestPreSubmitMismatchWithholdsEnter`.

- **History evidence is anchored on USER-PROMPT ENTRIES ONLY, and is placed,
  never counted.** A rise in the VISIBLE number of matching entries proves
  nothing: the conversation region is whatever the box leaves of the
  viewport, so a long box hides an older identical prompt at the verify and
  the same entry reappears when the lost text leaves the box (review H3). And
  no assistant, tool or spinner row may be the anchor (review r3 H1/M3): they
  stream, redraw and repeat, so an anchor taken from them vanishes (a correct
  queued send goes `unconfirmed`) or re-locates onto an older identical copy
  (gpt's `S → ❯ retry → S`: the old `❯ retry` counted as new). Entries are
  immutable once drawn and only ever appended — a queued entry keeps its place
  in their order while live output is inserted above it (`queued-c →
  queued-paste`). So the baseline records the ORDERED list of visible entries
  (`entryID`: kind + key), whether the top of the conversation was on screen
  (`topVisible`: Claude's welcome banner as the region's first rows, and
  NOTHING else — r3 review M3 removed a second "the conversation fits"
  rule, padding above the box or under an inline layout, because it matched
  none of the 31+ real 2.1.301 capture marks and, where it fired, a shrinking
  box revealed an older identical entry that then counted as new: a false ok.
  `TestTopVisibleOnRealCaptures` validates it against every real mark;
  `TestShrinkingBoxRevealingAnOlderEntryIsNoEvidence` is the counterexample.
  A synthetic screen that wants history evidence for a first entry must draw
  the banner, as real short conversations do), and the
  last entry's rows. `newEntriesFrom` places that list in the later screen's:
  the baseline must appear as an aligned run ending where it ended — whole,
  possibly under older entries a shrinking box brought back (refused when the
  top was seen, since nothing older exists), or as a prefix of the later list
  when entries scrolled off the top — and only the entries after its end are
  new. When the last entry itself scrolled off, a visible tail of its rows at
  the top of the region (`tailAtTop`) proves where it ended. NO candidate, or
  MORE THAN ONE (a run of identical entries), means nothing visible is
  attributable: no history evidence, and the transcript may still confirm.
  So an identical `continue` resent when only `continue`s are visible and the
  top is not, and a gated `/clear`, answer `unconfirmed` unless the transcript
  confirms. `TestRepeatedAssistantBlocksAreNoAnchor`,
  `TestQueuedSendConfirmedWhileLiveOutputChanges`,
  `TestIdenticalEntriesWithoutTheTopAreAmbiguous`,
  `TestRepeatedPromptUnderTheBannerIsConfirmed`,
  `TestHistoryEvidenceIsAttributedToTheFrontier`,
  `TestNoFrontierIsNoHistoryEvidence`, `TestInputAccepted`.

- **Transcript evidence is fresh by the prompt's SUBMIT time, never by when it
  was written or read.** Measured (research F11): a queued prompt is recorded
  AT QUEUE TIME as `{"type":"queue-operation","operation":"enqueue",
  "timestamp":…,"content":…}`, removed later (`"operation":"remove"`, reason
  `absorbed_mid_turn`), and its `queued_command` attachment is WRITTEN after the
  remove but carries the ORIGINAL enqueue timestamp. So the controller keeps a
  bounded log of prompt records (`promptLog`: real user entries, enqueues,
  attachments), each dated by the record's own timestamp — a dequeued prompt's
  user entry by its ENQUEUE's (`dequeuedAt`), so an older queued `continue` that
  runs after a new identical send's verify is never that send's (review r3 M2).
  An absorbed prompt never becomes a user entry and is dropped from the queue,
  so it cannot misdate the next identical send; nor can any OTHER queued
  prompt that never becomes one (r3 review M4): its `queued_command`
  attachment consumes the queue entry, and a dequeued entry dates only a user
  entry written within `dequeueMaxLag` (2 s) of its `remove` — so one restored
  to the box with Up/Esc, or removed for a reason F11 never measured, expires
  instead of dating the next identical prompt minutes later as old.
  `TestRemovedUnsentQueuedPromptDoesNotMisdateTheNextSend`,
  `TestDequeuedPromptStillDatesItsOwnUserEntry`. A record counts when it was
  read after the verify (sequence), its key matches, and `writtenSince` holds
  (at or after the verify, truncated to Claude's millisecond); no timestamp is
  never fresh. `TestTranscriptOldEntryConsumedLateIsNotEvidence`,
  `TestAcceptedByTranscript`, `TestQueuedSendConfirmedByEnqueue`,
  `TestEarlierIdenticalQueuedSendIsNotEvidence`,
  `TestAbsorbedQueuedPromptDoesNotMisdateTheNextSend`.

- **The pre-Enter verify is a SETTLE WAIT, never one read.** Claude Code
  2.1.301 can take 300–800 ms to DRAW typed text into its box (an Ink frame,
  worse under load), so a single read after the 150 ms `SendSettle` saw an
  empty box for text that had arrived (the real-Claude e2e, V1: correct sends
  refused, and a second copy that put the text in the box TWICE — `the box
  holds 96 of 48`). `settleBox` reads the box every `SendVerifyStep` (40 ms),
  each read a synchronous `CheckBox` (termios sample + fresh screen), until it
  VERIFIES; or until its content (`BoxCheck.Box`, verdict, detail) has been
  unchanged for `SendVerifySettle` (1 s) and still mismatches (except a
  BEHIND box, which is waited to the deadline: see the bullet after this
  one); or until `SendVerifyMax` (3 s) after the first ready read, capped by
  the readiness deadline. A not-ready read restarts the stability clock. **The verify has
  its OWN minimum window, `SendVerifyMin` (1.2 s from the verify's start),
  which the readiness deadline never cuts** (r4 M2): `settleBox` lifts its
  local deadline to that floor, so a send that became ready in the deadline's
  last moment, or a caller with `readyTimeoutMs:400`, still waits out the
  render lag instead of judging one read — the V1 shape again. The floor is
  above the settle interval, so a settled verdict always fits in it. The
  constants are protocol's and `SendBudget` counts them: the windows sit
  inside the readiness deadline, and the typing + `SendSettle` +
  `SendVerifyMin` + one `SendVerifyStep` overshoot are the attempt. The
  attempt is counted twice and `SendRetypeClearMax` paced keys once — terms
  that paid for an automatic retype and its clear, kept as HEADROOM so the
  public bound does not change (a short submit's bound is still 23 068 ms;
  the bound is only looser than the work). `SendVerifySettle` is above the
  worst lag measured, with margin, because text that is only slow to draw
  must verify rather than be reported as a box that stayed empty.
  `TestRenderLagVerifiesWithoutRetype`, `TestRenderLagRealController`,
  `TestRenderLagBeyondWindowIsMismatchNoRetype`,
  `TestVerifyWindowIsFlooredAtItsMinimum`,
  `TestSmallReadyTimeoutStillWaitsForTheDraw`,
  `TestReadyAtTheDeadlineStillWaitsForTheDraw`,
  `TestREQ4_RenderLagIsWaitedForNotRetyped`.

- **The final verify waits a BEHIND box to the deadline, unless typing
  stopped or the terminal reset since the first byte.** A box holding the
  start of what was written — more than `held` (what it held at the first
  byte: `expectBox`, or nothing), less than all of it, by `boxBehind`, the ONE
  definition — is a reader that has not taken the last write yet, not a
  mismatch. `settleBox` starts no settle clock and no verify window for it and
  reads every `SendVerifyStep` to the readiness deadline (floored at
  `SendVerifyMin`, so `SendBudget` already counts it). That applies to a
  SINGLE-write send too: a box holding part of one write is waited for, so a
  tail Claude dropped costs the whole deadline before the answer. Still
  behind there: `text_mismatch`, typed once, no Enter, `boxEmpty:false`, and
  the detail says the box held the start of the text and Claude Code had not
  drawn the rest by the deadline. Two cases are NOT waited for. A send whose
  typing stopped (the rest was never written). And a box behind once any read
  since the first byte saw `TermiosChanged`, because `resumeTyping` stops on
  a terminal reset and the final verify matches it: the box settles like any
  mismatch (`verifySettle` unchanged) and the detail names the reset
  (`behindReset`). A box equal to `held` (empty included) is NOT behind, so
  every empty-box path and its detail are unchanged. Before this, a reader
  stalled on the LAST write (claudish bench) was reported a mismatch 1 s
  after the box stopped changing, while the same box between writes was
  waited for. `TestAReaderThatStallsOnTheLastWriteIsWaitedFor`,
  `TestAReaderStillBehindAtTheDeadlineIsAMismatch`,
  `TestABehindBoxAfterATerminalResetIsNotWaitedFor`.

- **A box taller than its space is a WINDOW (fullscreen) or runs into
  SCROLLBACK (inline), and neither is "no box".** Measured on 2.1.329
  (`s11-overflow-fullscreen`, `s12-overflow-inline`). Fullscreen
  (`CLAUDE_CODE_NO_FLICKER=1`): the box scrolls inside a fixed window whose
  top rule reads `─── ↑ N more ───` and the `❯` row is hidden. In a session
  with an agent (`--agent`) or a name (`-n`) that rule also ends in the agent
  or session name, `─── ↑ N more ───…─── Explore ─` (`s13-overflow-agent`), and
  in a narrow pane no dash is left between the two labels
  (`s14-overflow-agent-narrow`). `findBox` takes that rule above continuation
  rows as a box, a lower rule `─── ↓ M more ───` (it never carries a name) as
  rows hidden below, and records `BoxAbove`/`BoxBelow`;
  a labelled rule is measured by its TOTAL `─` count, because in a narrow pane
  the label splits the run. BoxText is the visible window, `BoxShell` is false
  and no placeholder rule applies. A scrolled box is NEVER empty, whatever
  its window shows (`boxHolds`, the one emptiness test): rule h refuses it
  `box_not_empty` and `judgeBox` never answers `BoxEmpty` for it. A box with
  rows hidden BELOW is never verified, by ANY send (`non_empty` included): the
  cursor is not at the end of what it holds. One scrolled only above verifies
  as `scrolled_tail` iff its key is a non-empty SUFFIX of `inputKey(Exact)`,
  AND its on-screen state (`boxWindow`: the counts and the rows as drawn)
  differs from the state before the latest write that added a visible rune
  (`BoxExpect.WindowBefore`, threaded by `deliverGated` from the read that
  authorised that write) — with repeated lines a dropped chunk leaves an old
  window that still ends like the text — AND the window is not AMBIGUOUS
  (`windowAmbiguous`): it must not also end any shorter prefix of the key no
  shorter than `BoxExpect.ProvenBefore`, the text a VERIFIED box check last
  showed drawn (`deliverGated`'s `proven`: the gate's `expectBox`, then each
  verified `resumeTyping` read; `between()`'s readiness answer and the keys
  loop never advance it, so a text write dropped before printable keys stays
  unproven). A window that also ends such a prefix is what a reader that drew
  only part of the latest write would show, which repeated text makes
  possible (16 of 32 `x` drawn). An ambiguous window is "behind" and waits; a
  reader that finishes drawing resolves it. THE COST: a window periodic
  across its whole width with a period no longer than the unproven part
  never verifies, however much is drawn: typing stops, or Enter is withheld,
  at the deadline, and the detail says the window repeats. AND the mode is
  known from the pre-typing baseline (`BoxExpect.Pre`, required): bash mode
  is `pre.shell` OR (the box was EMPTY before typing and Exact starts with
  `!`, the switch), and then Exact must start with `!`, which is cut
  (`scrolledExact`) — the glyph is hidden. An unchanged window is "behind"
  (`behindOf`), so it only waits. Its acceptance baseline is the WHOLE text,
  never the window, for `scrolled_tail` and a scrolled `paste_token` alike
  (`scrolledBaseline`); a history entry matches it only IN FULL, never by the
  `historyMatchMin` prefix rule; `in_box` needs the whole window STATE of
  the verify (`boxWindow`), not only its rows. The first printable key
  after typed text waits for a VERIFIED box holding the WHOLE text
  (`typedNext`, the typed loop's own between-writes wait), never for a
  readiness answer: keys typed after a dropped text write can move a
  scrolled window to an end only text-plus-keys has (384 `x`, then
  `x,x,x,Z`). A text that never verifies stops typing, and no Enter is
  pressed. After a SCROLLED verify (`scrolled_tail` or a scrolled
  `paste_token`) no Enter is ever re-sent (`waitAccepted`'s `resend`):
  `in_box` is read as no evidence, so the send is `unconfirmed` unless
  evidence arrives, because a different draft with the same hidden count and
  the same visible rows is indistinguishable. Unscrolled sends keep the
  retry. Known limit: a TYPE send's `in_box` after a scrolled verify cannot
  tell such a draft either; it is only a report and nothing acts on it.
  Limits: text hidden
  above the window cannot be compared, so a wrong text with the right end
  verifies; a key over `inputKeyMax` is a mismatch. A labelled rule in a pane
  too narrow for the dash threshold is a rule when it is drawn across the
  pane (at least `cols-1` runes). `BoxCheck.Scrolled` sends
  both behind-checks to `boxBehindWindow` (the window inside the written key
  but not at its end; `held` cannot be checked). `expectBox` is refused on any
  scrolled box. Inline: the box grows past the viewport and its top rule and
  `❯` row scroll into the pane's scrollback, so `screenView` — the read both
  live readers (`readiness`, `InputAccepted`) parse — re-reads history in ONE
  `p.mu` read (`tailViewHistoryUntil`, newest first, stopping at the box's top
  rule or at a row no box contains, at most `boxHistoryMax`; history rows are
  walked to their own width) when the viewport holds no box and runs from row
  0 down to a box rule over prompt/continuation/blank rows only. It uses the
  re-read only when no dialog shows in the live rows (a dialog on the viewport
  always wins) and the box it finds ends at that rule and starts in history.
  The box is then whole and compared exactly; the conversation (`conv`,
  `Prompts`, `Working`) comes from LIVE rows above the box only, so a box that
  fills the viewport leaves none. `TestATypedSendWhoseBoxOverflowsTypesEveryWrite`,
  `TestATypedSendWhoseLastChunkNeverDrawsIsNotVerifiedByAnUnchangedWindow`,
  `TestABlankWindowOverHiddenRowsIsNotAnEmptyBox`,
  `TestAScrolledVerifyOffersTheWholeTextAsEvidenceNotTheWindow`,
  `TestAScrolledBoxInBashModeIsNotVerifiedForAPlainSend`,
  `TestTheScrollbackReReadNeverMasksADialog`,
  `TestAPartlyDrawnWriteOfRepeatedTextIsNotVerifiedByAScrolledWindow`,
  `TestADroppedTextWriteBeforePrintableKeysIsNotVerifiedByAScrolledWindow`,
  `TestAScrolledVerifyIsNotConfirmedByAHistoryEntryOfAPrefix`,
  `TestAReplacementDraftWithTheSameVisibleEndIsNotStillInTheBox`,
  `TestABashSendThatOverflowsFromAnOrdinaryBoxIsVerifiedAndConfirmed`,
  `TestALabelledRuleWithFewDashesIsABoxRuleInANarrowPane`,
  `TestADroppedTextWriteIsNeverHiddenByTheKeysAfterIt`,
  `TestNoEnterIsResentAfterAScrolledVerify`.

- **An emptied box is NEVER retyped, and nothing writes a clear.** A gated
  send types its text ONCE. An empty box does not prove Claude Code read the
  text: a Claude Code that drew its box and stopped reading stdin (measured
  under a concurrent boot, ~20 s) leaves the copy UNREAD in the pty, and
  anything written after it queues behind it. A ctrl-u is no cancel for
  unread bytes. "One ctrl-u deletes one wrapped row and is a no-op on an
  empty box" (measured on 2.1.330) holds only when each ctrl-u reaches Claude
  Code in a short read of its own WHILE it is reading: Claude Code ignores
  ctrl-u inside a read of about 64 bytes or more, and its early-input capture
  drops every byte below 0x20 except TAB/LF/CR while keeping the printable
  ones. So a clear plus a second copy queued behind an unread first copy
  lands, when Claude resumes reading, as TWO JOINED COPIES. And nothing seen
  from outside proves an emptied box LOST its text: a termios reset does not
  (libuv's raw mode uses `TCSADRAIN`, which does not flush the input queue),
  and a 3 s blank does not. No pty-side proof of a drained input queue would
  cover bytes Node has read into userspace and not processed, so the retype
  is removed rather than gated.
  What the settle wait observed still decides the ANSWER, which is always
  `not_accepted`/`text_mismatch`, `typed:true`, no Enter, and a detail
  suffix chosen in this order (clients key on its words). The main message
  is "the input box does not hold what was typed (...); Enter was not
  pressed, nothing was submitted, and the box may hold partial text", except
  for the two `maybeSubmitted` cases, which say it is unknown whether another
  Enter submitted it:
  `sawText` — the box showed the text and then emptied (the foreign-Enter
  bullet's message, `maybeSubmitted`); a box not empty for the whole settle
  interval — no suffix; `BoxExpect.Pasted` — "a paste is never retyped";
  `boxSettle.convChanged` (sticky; r5 M1) — the conversation changed or a
  turn started since the PRE-TYPING baseline (`BoxExpect.Pre`: `convKey`,
  the region above the top rule minus the parser's own spinner rows and
  faint runes; a spinner APPEARING; the registry going `busy`), so "another
  writer may have submitted it" (`maybeSubmitted`), never "nothing was
  submitted"; `boxSettle.termiosChanged` (`BoxExpect.TypedAt` →
  `BoxCheck.TermiosChanged`) — "it stayed empty, and the terminal reset its
  stdin ... so it was not retyped"; `boxSettle.neverDrawn` — EVERY read of
  the WHOLE verify window (`SendVerifyMax`) was ready and empty with no
  termios change: "it stayed empty on every read of the whole 3s verify
  window (never drawn) ... so it was not retyped"; otherwise the
  "no stdin reset" detail, with the deadline (`windowCut`) or "not seen empty
  on every read" variant. To observe never-drawn, `settleBox` does NOT
  conclude a blank box at the settle interval when the full window fits
  before the (floored) deadline; it runs on to 3 s, so text drawn late inside
  the window still verifies (`TestDrawnLateAt2500msIsNotRetyped`). The reply
  never carries `retyped` or `retypeCause`. Every such error states
  `boxEmpty` (see the serialisation bullet): true when the final verify read
  the box empty, false when it held text. `judgeBox` refuses a box holding
  more than one paste token newer than `PasteAbove` on EVERY verify, and
  `CheckBox` flags it `Excess` (`newPasteTokens`).
  `TestStalledReaderNeverGetsASecondCopy` (a stalled reader that reads the
  backlog in one ≥64-byte chunk: one copy, no 0x15, no Enter),
  `TestReadButUndrawnTextIsSubmittedOnce`,
  `TestNoEmptiedBoxSendWritesAClearOrASecondCopy`,
  `TestNeverDrawnIsTypedOnceAndNotRetyped`,
  `TestTerminalResetIsTypedOnceAndNotRetyped`,
  `TestEmptiedBoxIsTypedOnceAndNotifiedOnce`,
  `TestRealControllerNeverRetypesAnEmptiedBox`,
  `TestDrawnPartiallyIsNotRetyped`,
  `TestDeadlineShorterThanWindowIsNotRetypedNeverDrawn`,
  `TestNeverDrawnInterruptedByANotReadyReadIsNotADrop`,
  `TestEmptyWithoutTermiosChangeIsNotRetyped`,
  `TestCheckBoxReportsTermiosChangeSinceTheFirstByte`,
  `TestPartialBoxIsNeverRetyped`, `TestDoubleTextIsMismatchNoEnter`,
  `TestExcessSeenOnceThenEmptyKeepsTheExcessDetail`,
  `TestEmptyShorterThanSettleIsNotRetyped`,
  `TestNotReadyReadRestartsTheSettleClock`, `TestPasteIsNeverRetyped`,
  `TestTwoNewPasteTokensAreAMismatch`,
  `TestSilentDropWithAnUnchangedConversationIsNeverDrawn`,
  `TestTerminalResetWithAConversationChangeNamesTheChange`,
  `TestBoxEmptyOnEveryTextMismatch`,
  `TestREQ4_LostTextIsTypedOnceAndNotRetyped` (reset),
  `TestREQ4_SilentlyDroppedTextIsTypedOnceAndNotRetyped` (fakeclaude
  `FAKE_DROP_SILENT_ONCE=1`, never drawn).

- **An emptied box may have been SUBMITTED by somebody else, so that is asked
  first, and the reply never claims magmux's Enter.** A human
  keystroke (`writePTY`), a `noGate` send or a remote `input` op takes no
  typing token, so its Enter can submit this send's text while it sits in the
  box (r3 review M2). The gate's post-token read carries `InputReadiness.Pre`,
  an acceptance baseline for the content about to be typed
  (`ReadinessQuery.Baseline`), taken from the SAME read that authorised the
  first byte — no extra read between that check and the byte. Whenever the
  settle wait ends on an empty box, `InputAccepted(pre)` runs first: a new
  user entry or fresh transcript record for the text means it was taken, and
  the send answers ok with **`accept:"submitted_by_other"`**, that evidence,
  and **`enter:false`** — on a gated reply `enter` says whether MAGMUX pressed
  Enter, and here it pressed none (r4 M3a/b). That holds for a TYPE send too:
  its text is no longer in the box, so `in_box` would be false and
  `confirmed` would claim a submit magmux did not make. No baseline means the
  check cannot answer, and the send reports the empty box as it saw it. When
  there is no evidence YET (the history blind spot, a lagging transcript) and
  the box showed the text before it emptied (`sawText`), the error never says
  "nothing was submitted": it says the box emptied without magmux's Enter and
  that it is unknown whether another Enter submitted it, because a caller
  that believed "nothing" would retry into a duplicate (r4 M3c).
  `TestSubmittedByAnotherEnterIsNeverRetyped`,
  `TestSubmittedByAnotherEnterRealController`,
  `TestForeignSubmitIsReportedAsSuch`,
  `TestTextThatLeftTheBoxIsNotNothingSubmitted`.

- **History shows a collapsed paste EXPANDED, so a paste is confirmed by the
  text it SENT.** Claude 2.1.301 never writes a `[Pasted text #N]` history
  entry; `matches` therefore also accepts `e.Key == b.SentKey`, and a paste
  send sets `Exact` whenever the box was empty and no editing key ran.
  `TestMatchesShortPasteBySentKey`, `TestLongAutoSendVerifiedByToken`.

- **`bootDone` is "a boot reset was seen, OR `bootFloor` (3.5 s) has passed
  since the FIRST RAW SAMPLE" — and it gates only the FIRST ready.** The
  reset can come after the box is drawn, so "box visible + raw + 1 s still" is
  not enough on its own. The floor is measured from the first raw sample, not
  from the fork, because for a wrapper (claudish) the fork starts the wrapper,
  and the first raw sample is the first moment Claude itself owns the terminal.
  Once a pane has been ready, the same not-ready conditions report
  `terminal_not_ready` / `no_input_box` instead of `starting`, because they are
  a regression, not a boot. `TestReadinessF3Timelines` walks every measured
  timeline; `TestReadinessPrecedence` pins rules a–i in order.

- **The sampler is HISTORY; the synchronous sample is the AUTHORITY.** The
  `ttyWatch` goroutine (20 ms while hot: 20 s after spawn, 5 s after any change,
  2 s after a demand; no goroutine at all when cold) only keeps `FirstRawAt`,
  `ChangedAt` and `SawReset` for the boot and settle rules. Every DECISION —
  the readiness demand, the post-token re-ask immediately before the first
  byte, the between-writes check, the pre-Enter `CheckBox` — takes its own
  `sampleNow` and a fresh screen read. A 20 ms-old sample is exactly the size of
  the window the reset lives in. `TestEveryDecisionSamplesSynchronously` counts
  the reads; `TestSampleNowIsTheAuthority`.

- **Deadlines are VALUES; execution is Quiesce-only.** `readyTimeoutMs`
  (0 → 10 s, clamped at 60 s, < 0 `bad_request`) becomes ONE `time.Time`
  computed when the delivery starts, shared by the gate, the token wait and the
  pre-Enter re-wait; it is never a context deadline. The ctx a delivery pauses
  on is the lane item's or a `Hub.ExecContext`, which only Quiesce cancels, so a
  caller's timeout ends the caller's wait and never truncates a delivery
  half-typed. `sendBudget` (`protocol.SendBudget`) is the ONE upper bound —
  the client's wait, `Op.Budget` and every transport default use it — and
  `TestSendBudgetBoundsLongKeysList` / `…LongTypedText` hold the real delivery
  under it. No `treeMu` and no `p.mu` across any wait (`TestGateWaitHoldsNoTreeMu`).

- **The typing token serialises DELIVERIES, not connections, and has an
  order.** Two connections' lanes for one pane are independent, so without it
  their gated sends would type into each other. The token is a cap-1 channel per
  pane in `Magmux.typingTokens` (created lazily, never removed — the slot
  table's own rule, so a delivery's token cannot be swapped while held). It is
  acquired holding NOTHING, against the same deadline, and is the head of the
  order `typing token -> treeMu -> p.mu`. After acquiring it the delivery
  re-asks readiness, because the wait may have been long; only that re-ask
  authorises the first byte — and nothing but `NotifyInput` may stand between
  it and that byte. A keys-only send pauses `keyGap` before its first key, so
  it RE-ASKS after that pause, and a not-ready answer sends it back to the gate
  with nothing written (review H4); the time spent back in the gate counts in
  `waitedMs`. `NotifyInput` itself fires exactly ONCE, inside the first actual
  delivery write (or before the Enter of a submit that typed nothing), after
  the last readiness check that authorised it — never for a send that wrote
  zero bytes (review r3 M1/M3). Timeout is
  `busy`/`typing_in_progress`, nothing typed.
  `TestTypingTokenSerialisesConnections`, `TestTokenDeadlineIsTypingInProgress`,
  `TestFirstKeyRechecksReadinessAfterItsGap`, `TestFirstKeyNotReadyToDeadlineIsBusy`,
  `TestResumedFirstKeyNotifiesOnce`, `TestWaitedCountsTheReenteredGate`.

- **A typed chunk is written only after the box shows the chunks before it.
  Readiness is not that evidence, and neither is a pause.** `decideReadiness`
  never compares the box with the text (rule h needs `Types`), and a Claude
  Code that reads its input late still shows the earlier box, raw, with
  nothing changing. So it answers ready while nothing is read, magmux kept
  writing every 8 ms, and Claude took more than 800 characters in one read and
  recorded them as `<pasted_content>` (claudish bench: 7 of 32 under load). So
  `typedNext` runs `resumeTyping` (the same wait as the bullet below, every
  `typedVerifyStep` = 10 ms) before EVERY typed write after the first, on a
  box that was empty, or held exactly `expectBox`, at the first byte; a box
  whose content is not knowable still gets only the readiness check, paced by
  `typedChunkGap` as before. The verified loop has no gap. Each per-chunk wait
  has its own floor, `typedChunkMin` (1.2 s, above the ~800 ms render lag),
  which the readiness deadline never cuts — the same idea as `SendVerifyMin` —
  because otherwise the ONE deadline covers the whole typing phase and a
  reader slow on every chunk is stopped partway through a long prompt
  (`TestASlowReaderIsNotCutOffByTheSharedDeadline`); `SendBudget` counts the
  floor per typed write. A box that holds a strict PREFIX of the written text
  while still holding what it held at the first byte (`boxBehind`, empty
  included when nothing was held) is a reader that has not caught up: it
  waits to the deadline and is never concluded `box_changed`. A box that LOST
  its `expectBox` content is not behind. Consequence: a typed send whose box never
  shows its first chunk stops after ONE write, which is the rule, and
  `TestNoEmptiedBoxSendWritesAClearOrASecondCopy`'s typed rows say so.
  `TestTypedChunkWaitsForTheBoxToShowThePreviousChunk` (a late reader whose
  box lags its input by 200 ms) fails with the old loop: 3 of 4 writes landed
  on a box that showed none of the earlier ones.
  `inputKey` cannot see whitespace, so a write of blanks or a typed newline
  "matches" before it is read: the gated path therefore re-cuts the writes
  (`evidencedWrites` over `typedWrites`) so every write but the last ENDS with
  a visible rune, carrying a write's trailing whitespace into the next one;
  whitespace at the end of the text rides in the last write, which the final
  verify evidences. A re-cut write past `pasteCollapseRunes` (runes or bytes)
  would be taken as a paste, so that send is `bad_request` before any byte.
  The ungated path and `TypedWriteCount` keep `typedWrites` as it is.
  `TestEvidencedWrites`, `TestABlankRunPastThePasteThresholdIsBadRequest`,
  `TestABlankRunIsNotTypedAheadOfTheBox`.
- **`expectBox` turns rule h from "empty" into "exactly this".** With it set
  and `Types`, the box must hold exactly `expectBox` (by `inputKey`, never in
  bash mode), otherwise `box_not_empty`, an empty box included, and every box
  check after that expects `expectBox` + what was written (`prefix` in
  `deliverGated`), `Pre`'s baseline too. It is `bad_request` on a send that is
  not gated (`admitSend`), because a precondition nothing checks is not one.
  `magmux --help` advertises both rules as `capabilities: typed-verify
  expect-box`, which drivers probe; keep that line when either changes.
- **A not-ready answer BETWEEN writes is waited out, not obeyed, and the
  reply says how far typing got.** A typed text goes in 32-rune chunks with a
  readiness check before every chunk after the first; one box-less frame there
  (rules e/g, correct for a FIRST byte) used to end the typing for good,
  silently: the rest was never written and the reply was a bare
  `text_mismatch`. Now a dialog still stops it (busy, typed), and anything
  else goes to `resumeTyping` in `deliverGated`: the typing token stays HELD
  (releasing it would let another delivery type into a half-written box, and
  `regate` would refuse this send's own prefix as `box_not_empty`), and it
  polls `CheckBox` every `gateStep`, to the SAME deadline, expecting EXACTLY the
  text written so far (`TypedAt`, `Pre`, `Pasted`/`PasteAbove` as the final
  expect). That read is the authority for the next byte; a verified box (or an
  empty one for a prefix with no visible rune) lets the next write go at once.
  It stops for good on a dialog, `TermiosChanged` since the first byte
  (`terminal_reset`: typing on could join copies), a box holding something
  else unchanged for `verifySettle` (`box_changed`), the deadline (still not
  ready, or a box still changing: `deadline`), Quiesce, a
  dead pane, and — in the keys loop, where the box's content is unknowable
  after an editing key or a collapsed paste — at once (`not_ready`). The typed
  loop always resumes. Nothing is retyped and nothing is cleared. A stopped
  send never presses Enter and never answers ok or `in_box`, even when its
  unwritten tail is blank and the full box verifies (a typed send can no
  longer leave a blank tail unwritten: it rides in the last write), and never takes the
  `submitted_by_other` path. Every reply of a gated send that wrote carries
  `writes` / `writesTotal` (text chunks plus keys; the Enter and Escapes are
  not counted; an ok reply has them equal), and an error whose typing stopped
  short carries `typingStopped` (`protocol.TypingStopped*`). They are set in
  ONE place: `finish` puts `rep.typing()` on any `*protocol.Error`, and
  `addTo` on an ok result. `NotifyInput` still fires once, and the resume's
  time counts in `waitedMs`. Known limitation: the resume shares the send's
  own readiness deadline and has no floor of its own (unlike `SendVerifyMin`
  for the final verify), so a long typed prompt that spent most of the
  deadline in the gate can stop with `typingStopped` `deadline` on a late
  blink; it is reported, never silent. `TestOneNotReadyBetweenWritesKeepsTyping`,
  `TestTypingStoppedAtTheDeadlineIsReported`,
  `TestResumeStopsAtTheDeadlineOnABoxStillChanging`,
  `TestResumeStopsOnATerminalReset`, `TestResumeStopsOnASettledDifferentBox`,
  `TestResumeWaitsForAPrefixDrawnLate`, `TestKeysLoopStopsWhenTheBoxIsUnknowable`,
  `TestATokenHeldThroughTheResume`, `TestAStoppedSendWithABlankTailPressesNoEnter`,
  `TestDialogBetweenChunksStopsTyping`.

- **`ttyWatch.mu` is a LEAF.** Never held across `read()` (the ioctl), never
  while taking another lock; `heat` may start the goroutine under it because a
  `go` statement is not blocking I/O. History never steps backwards: a sample
  older than the newest stored one is dropped, though `sampleNow` still returns
  its own read.

- **Termios is read through `SyscallConn().Control`, never `Fd()`.** Control
  holds a reference on the descriptor, so a master closed by another goroutine
  fails cleanly ("use of closed file") instead of the ioctl landing on whatever
  file the kernel has since given that number; `Fd()` would also switch the
  master to blocking mode under the read loop. On a master the kernel reports
  the SLAVE's termios on both darwin and linux. `TestMasterReportsSlaveTermios`
  (proven on both), `TestReadModeAfterCloseErrs`.

- **The override is written `--settings=<Q>`, the flag and its value must be
  ADJACENT, and discovery reads `launchLine`.** Claude reads only the LAST
  `--settings`, so magmux merges into the caller's last one (a
  `map[string]json.RawMessage` merge: every other key survives byte for byte)
  instead of appending a competitor. The `=` form is one token because
  `extractClaudePrompt` skips a flag as one token and would otherwise return the
  JSON as the prompt. Q has no space and no `'` (both rewritten as JSON `\u`
  escapes inside strings), so it is ONE shell word in single quotes — which is
  also why only POSIX shells are rewritten. The two-token `--settings <w>` is
  merged only when the bytes between them are blanks: a redirection, comment,
  continuation or assignment-shaped word there makes the launch `unparsed` and
  byte-identical, because the rewrite replaces one contiguous span and would
  otherwise eat it. `p.launchLine` keeps the PRE-rewrite `-c` string, and
  `extractClaudePrompt`/`extractClaudeCwd` read it, so discovery sees exactly
  what it saw before. `TestRewriteClaudeLaunch` (every row also checks that
  every skipped unit survives in order), `FuzzRewriteClaudeLaunch`,
  `TestExtractReadsLaunchLine`, `TestDirectPaneRunsRewritten`.

- **A settings FILE is merged into a private copy, and the sweep proves an
  owner dead before it deletes.** `<sockdir>/magmux-settings-<euid>` is created
  0700 and re-verified (a directory, not a symlink, ours, exactly 0700) before
  every use — the token-file rule applied to a directory; a dir that fails is
  `unparsed`, never chmod'ed into shape. Copies are
  `magmux-<pid>-settings-*.json` at 0600, removed by `reapChild` (so both
  `waitForChild` and `unwindPane`), on spawn failure, and by `Main`'s deferred
  `removeOwnSettings` (a defer, not `restore()`, which returns early headless).
  `sockdir.ReapSettings` removes a name only when it matches, its pid
  round-trips, is not ours, is a regular file, and `pidIsGone` — evaluated last.
  `TestReapSettings*`, `TestSettingsDirRefusesForeignMode`,
  `TestSettingsTempFileRemovedOnReap`. Every path resolves in the CHILD's
  context (review M5): the copy's path is made ABSOLUTE before it is emitted
  (a relative `--sock-dir` would otherwise land a relative name in a command
  that may `cd`), and an unquoted `~/` value is expanded with the child's HOME
  — `cfg.Env`'s last `HOME=`, else the inherited one — or is `unparsed` when
  that HOME is empty or relative, or when a command before the invocation could
  have changed it. "Could" is an ALLOWLIST (`homeKept`, `homeSafeCommands`):
  a preceding command keeps HOME only if it is `cd`/`pushd`/`popd` or a few
  inert builtins with every word literal and no assignment, so
  `cd /x && claude --settings ~/s.json` resolves, while an assignment, `export`,
  `env`, `eval`, `source`/`.`, a function definition, an expansion
  (`${HOME:=x}` assigns) or any unknown command leaves it `unparsed`.
  `TestSettingsCopyPathIsAbsolute`, `TestTildeSettingsUseTheChildsHome`,
  `TestTildeSettingsAfterPlainCd`.

- **Nothing may set `msg.sub` on an `opMsg`.** An op that runs `send` already
  OCCUPIES the lane; a `sub` would enqueue the delivery on that same lane
  behind itself — a self-deadlock. `TestOpSendHasNoSub`.

- **Readiness changes do not emit.** `Snapshot.Input` is a 4 Hz VIEW published
  by `Poll`; it is deliberately left out of `snapshotChanged`, so a pane
  flickering between `starting` and ready neither floods subscribers nor files
  an IN row (`observed` stays `recordObserved`'s). It is advisory: a send
  decides on its own synchronous reads. `TestInputChangeDoesNotRecordObserved`.

- **Every site that SERIALISES an error carries `reason` (and `typed`) beside
  `code`.** The rule, to re-check whenever an emit site is added:

  ```
  $ grep -rn 'protocol\.Error{\|\["code"\] *=' --include='*.go' . | grep -v _test.go
  ```

  Every hit must set `reason`, and `typed` where it serialises a
  `protocol.Error`. The one hit that is not an error is `plugin_exited`'s
  process exit code in `plugin/host.go`. `typed` is set on every error a gated delivery returns after
  its first byte, never on an ungated send, and a plugin's own errors never carry
  it. Every `busy` on the wire carries a reason (`queue_full` / `in_flight` for
  the hub's own). `TestReplyCarriesReasonAndTyped` covers the socket, HTTP, WS
  and SSE; `TestCommandResultCarriesReasonAndTyped` Firebase. `boxEmpty`
  (`protocol.Error.BoxEmpty`, `BoxEmptyOf`; stated on every gated
  `text_mismatch`, emitted only when stated) rides with `maybeSubmitted` at
  the same sites (`TestSocketReplyCarriesBoxEmpty`, `TestReplyCarriesBoxEmpty`).
  So do `writes`, `writesTotal` and `typingStopped` (`protocol.Error.Typing`,
  `TypingOf`, written by `Typing.AddTo` so the keys are spelled once; stated on
  every error of a gated send that wrote, emitted only when stated, and
  `typingStopped` only when writes < writesTotal). The client decodes all
  three onto its error. The same tests cover them, plus the plugin host's
  `replyBytes` test and `TestClientUnwrapKeepsReasonAndTyped`.

- **R6: an ungated send is byte-identical to before — bytes, reply and ack.**
  `sendReport.addTo` adds nothing when `Gated` is false, and a `noGate` send is
  ungated. `TestUngatedSendIsByteIdentical` pins the golden PTY bytes for both.

### Panel-as-wire-tap invariants (routing, replies)

- **The panel is a wire tap on ONE exchange, and is not a participant in it.**
  The exchange is between the **controller** (whatever is driving) and the
  **controlled agents** (the panes). An MCP client is not a third party: it is
  just another controller, reaching magmux through `magmux mcp` translating
  `tools/call` into the same socket verbs anything else would send, and that
  process hop is plumbing. So there is **no third row class and no
  self-reporting** — the panel never records something magmux did on its own
  behalf. Two directions only: `▶ OUT` is the controller's request as it
  arrived on the socket, `◀ IN` is magmux's own observation via
  `pollControllers`. The moment the panel reports on itself, "who closed pane
  2" becomes a question it has to answer about itself, and the provenance model
  the whole instrument rests on is gone.

- **`observed` and `ctrlStep.state` are written in exactly ONE function,
  `recordObserved`.** An ack/reply from magmux renders inline on the OUT row it
  answers (the indented `⇦`) and must NEVER close a turn — a request magmux
  accepted is not a turn the session completed, and letting the ack close it
  makes `done` count magmux's own bookkeeping. This is a grep-able invariant:

  ```
  $ grep -n 'observed *=\|observed++\|steplog\[i\].state = ' mux/control.go
  ```

  must hit `recordObserved` and the run-zeroing in `recordStart`, and nothing
  else.

- **Outstanding is evaluated PER ROUTE, never globally.** `r.sent > r.observed`
  on the route, not `cp.sent > cp.observed` across the panel. A global counter
  lets one pane's boot-time idle close a different pane's outstanding step —
  that is the "done 1 against zero instructions" bug above, resurrected at N
  panes and much harder to see. A pane with no route is ignored entirely, so
  panes the controller never touched cannot flood the stream.

- **The status-bar digest is the panel read through a keyhole, and invents no
  third number.** With the panel hidden by default, the bar is the only place a
  controlled run announces itself, so it carries the panel's own `sent` /
  `observed` under the same provenance rule — `▶` is what the controller asked
  for, `◀` is what magmux observed. Reconciling them into a single "progress"
  figure would be a second, quieter provenance model beside the panel's. It
  reads through `ControlPanel.digest()`, the same lock-free value-copy pattern
  as `snapshotLocked`: `renderLocked` already holds `treeMu.RLock`, the order
  `treeMu -> cp.mu` is legal, and the reverse never is — so `cp.mu` is taken
  and released inside `digest()` and never held across rendering. The digest
  degrades signal → state → counters and is bounded by `m.cols`, counters
  included: a bar that overruns wraps onto the pane above it, and corrupting a
  session's output to announce magmux is the exact opposite of the point.

- **Replies are opt-in per message and unicast.** Only a message carrying an
  `id` gets one, and it goes only to the connection that sent it — never
  broadcast, and **never recorded into `m.finalEvents`**. `finalEvents` is
  replayed to a client that connects during teardown, so a reply in there would
  land after `results` and break the `results` → `shutdown` → EOF ordering every
  subscriber relies on.

- **`exit` has no delivery guarantee; `results` does.** `exit` is a live
  broadcast from `waitForChild`'s own goroutine and is never replayed to a
  connection. Under `-w` that goroutine races the teardown `-w` triggers: the
  read loop sets `dead`, the render loop closes `m.quit`, and the socket server
  can broadcast `results` and close every subscriber before `cmd.Wait` has
  returned — so the `exit` is simply gone. A test that reads its answer out of
  an `exit` event under `-w` therefore flakes at a few percent against a magmux
  that works. Either assert on `results`, or drop `-w` and quit deliberately
  with the Ctrl-G `q` chord once the event has landed
  (`TestSocketIDFlagBindsNamedSocket` and `TestSocketReaderAcceptsLargeLine` do
  the latter). This has now been diagnosed twice; it should not be a third time.

- **The ATTENTION view is a second VIEW of the one panel, and it is not part of
  the exchange.** architecture-v4 decision 8: there is exactly ONE panel pane
  and ONE set of anchor fields, so a second panel would mean a second toggle, a
  second anchor to keep valid across `removeLeafLocked` and a second refusal in
  `splitFits`; a second view is a frame function and a key (`v` on the focused
  panel, `Ctrl-G a` to reveal it and switch in one). It is its OWN view rather
  than rows in the stream because an attention row is NEITHER direction of the
  wire tap — nobody asked for it, and it is about sessions the controller may
  never have touched, on panes that may not exist. Nothing in `mux/obspanel.go`
  touches `sent`, `observed`, a route or the signal stream, which keeps the
  grep-able invariant above hitting only `recordObserved` and `recordStart`.
  The status bar is deliberately left alone for the same reason: its digest is
  the panel's own two counters under the panel's own provenance rule, and an
  attention count beside them would be a second, quieter model in the one place
  a controlled run announces itself.

- **The obs SINK may hold `cp.mu` and `treeMu` NEITHER across a channel receive
  NOR in that order.** Both halves are live and both were watched failing.
  architecture-v4 §2 — *the hub never blocks on a subscriber, which is what
  makes it safe for a subscriber to block on the hub* — is what lets the sink
  park on `for d := range sub.C()`; a lock held across that receive breaks the
  rule from the other side, and cp.mu in particular stops every frame magmux
  draws, because `renderLocked` takes it under `treeMu.RLock`. And `cp.mu` ->
  `treeMu` is the documented order inverted, which is a silent HANG rather than
  a race report. So: derive on the sink's goroutine holding nothing, take each
  lock, copy, release. `TestTheSinkNeverTakesTreeMu` scans the AST for the
  second rule, because an absence cannot be shown behaviourally —
  **a lock inversion between two READ locks does not deadlock until a treeMu
  WRITER queues between them**, so a concurrency test without one passes
  against a broken build. Its behavioural twin,
  `TestThePanelIsSafeUnderASinkAndARenderLoopAtOnce`, has a treeMu WRITER
  goroutine for exactly that reason, and it was added after watching the
  inversion pass without one.

### Hub invariants (`hub/`: the registry, the bus, the lanes, the teardown)

- **`hub` must never import `mux`, and that is the whole architecture in one
  sentence.** The hub is the application port: it knows an op name, a spec and a
  func, and it knows how to turn bytes into somebody's connection. It does not
  know what a pane IS. `mux` registers its built-ins INTO it
  (`mux/ops_builtin.go`) and installs its streamer as the `Watcher`; the socket,
  HTTP, WebSocket, SSE and Firebase are driving adapters that hand it a `Caller`
  and a `Sink`. Break the direction and every one of those packages becomes
  untestable without a terminal, which is exactly what they were split out to
  avoid. `cmd/magmux/import_direction_test.go` is the guard, and it has a
  negative control: adding a deliberate `mux` import to `hub` must fail it.

- **`hub.mu` is a LEAF, and the only order inside the package is
  `hub.mu -> sub.mu`.** It is never held across an `OpFunc`, a `Sink` call, or
  anything else that can block, and no lock of `mux`'s is ever taken while it is
  held. A registry lock held across a plugin's op — which is a round trip to
  another process — would stop every other transport for the duration.

- **Registration and unregistration are per SOURCE, never per op.**
  `Register(source, ops…)` / `UnregisterSource(source)` with `"magmux"` for the
  built-ins and the plugin's name otherwise. A plugin that dies takes exactly
  its own ops with it, and `Rev` changes so a client can tell that the op list
  it cached is stale — which is what `ops_changed` carries and what makes MCP's
  `notifications/tools/list_changed` possible at all.

- **`Publish` never blocks, and that is the bus's entire contract.** It takes
  already-marshalled bytes and hands the SAME slice to every live `Sub`. Each
  `Sub` owns a bounded FIFO (`fifoMaxMsgs` 1024, `fifoMaxBytes` 8 MiB) and one
  writer goroutine, so a subscriber that stops reading fills its own queue and
  is closed with `slow_consumer` — alone. If publishing could block, one laptop
  lid would stop magmux for everybody, and the symptom would be no error
  anywhere. `TestPublishNeverBlocksOnAStalledSink` and
  `TestOverflowClosesOnlyThatSubscriber` drive the FIFO directly — filling a
  kernel socket buffer on loopback can take megabytes, so that is where the
  shedding rule is actually proven — and `test/rc/case6-slow-client.ts` stages
  the same failure on a real stack, where what it can show is that the stall was
  CONTAINED.

- **The connect-time aggregate is the `head`, and it is NOT in the FIFO.** Every
  subscriber's first message is the aggregate, on every transport, and it cannot
  be discarded — a `Finalize` landing between registering a `Sub` and starting
  it must still let it through first (`TestFinalizeReplayOrder`,
  `TestSSEDeliversTheAggregateFirst`). The property it buys is that there is no
  window in which an event is published, missed by the aggregate and missed by
  the stream: `handleSocketConn` used to build the aggregate BEFORE it
  registered, and anything published in between was simply lost.

- **A lane OUTLIVES its connection.** A `send` is not one write — it is text,
  then a key every 20 ms, then a pause, then Enter — so a one-shot client
  (README's `nc -U`) reaches EOF while its second instruction is still queued
  behind the first one's pacing. On close a lane accepts nothing new and DRAINS
  what it holds. Dropping the queue instead loses an instruction silently, on
  exactly the client shape most likely to hit it (`TestOneShotSendSurvivesClose`).
  The READ side has the same rule, one step earlier: such a client has often
  hung up before the aggregate is written, so that write fails with EPIPE while
  its lines sit unread in the receive buffer. `sockSink` therefore only
  `CloseWrite`s on EPIPE while the reader is still running, and whichever of
  the two finishes LAST closes the fd (`readerFinished`). Every other failure
  is still a full Close. When `TestOneShotSendSurvivesClose` failed about one
  run in two hundred, the cause was this bug, not machine load.
  `TestOneShotSendSurvivesAggregateWriteFailure` forces the order through the
  `m.sockBeforeRead` seam.

- **`Quiesce` is the only thing that discards a queued item unrun, and it says
  so.** It calls `Discard` rather than dropping the item, because the panel has
  already shown that request as an OUT row and a request that vanishes between
  the panel and the pane is the one thing the panel exists to make impossible.
  The item's `ctx` is cancelled by `Quiesce` and by nothing else: a caller's own
  timeout ends that CALLER'S WAIT and never reorders or truncates a lane.

- **`ExecContext` extends the same rule to the paths that have no lane.** REST
  and Firebase call `Hub.Call` with the CALLER'S ctx, so before it a REST
  timeout or a client disconnect cancelled a send between chunks and left half a
  prompt in the box. `Hub.ExecContext(ctx)` returns `ctx`'s values with none of
  its cancellation — `context.WithoutCancel`, wrapped in a cancel registered in
  `h.calls` and counted in `h.inflight` in the same critical section as the
  `closing` check — so Quiesce, and only Quiesce, cancels it, and Quiesce's
  grace waits for it like an op in flight. `dispatchOp` runs `send` under it
  on EVERY path, so there is one rule rather than one per transport; the
  delivery calls `release` when it finishes. A caller giving up gets `timeout`
  and the text and the Enter still land. `TestExecContextCancelledOnlyByQuiesce`,
  `TestCallerTimeoutNeverCancelsDelivery` (socket `call` and REST) and
  `TestRESTSendTimeoutDoesNotTruncate` pin it.

- **`Op.Budget` is how an op's DEFAULT wait learns how long the op can take.**
  It is hub-internal (not on the wire `OpSpec`): `send` registers
  `sendBudgetOf`, which is `sendBudget` for a gated pane and 0 otherwise, and
  `Hub.DefaultWait(op, args, base)` is `max(base, Budget(args))`. Every
  transport's default goes through it — `call` with no `timeoutMs`, REST, the
  WebSocket — so no default constant can be shorter than the send it waits
  for: 500 keys come to ~29 s, past every fixed default there was. An EXPLICIT
  `timeoutMs` is honoured as given. `Budget` runs with no hub lock held and may
  take `treeMu.RLock` (it resolves the pane). `TestDefaultWaitIsMaxOfBaseAndBudget`
  and `TestDefaultWaitUsesBudget` pin it.

- **The torn-write rule is why `Sink.Write` returns an `n` at all.** `n > 0`
  means bytes may have left the process, so the stream is mid-line and NOTHING
  may follow it — the subscriber gets EOF without its finals, because splicing
  `results` into a half-written line is worse than not sending it. `n == 0`
  leaves the stream line-aligned and the finals can still be written. Only a
  sink over a plain `net.Conn` can honestly report `n == 0`; a TLS or buffered
  sink (`wsSink` under TLS, `sseSink` always) must report every failure as torn,
  because after a `tls.Conn` write times out the TLS state is corrupt and a
  `ResponseWriter.Write` counts bytes buffered rather than bytes sent.
  `TestFinalizeTornWriteRealSocket` and `TestFinalizeTornWriteSSE` pin both
  halves.

- **`Finalize` bounds the whole teardown with ONE absolute deadline.** The
  message already in flight gets `finalCut` (500 ms); everything after it — the
  pending aggregate, then `results`, then `shutdown` — shares `finalDeadline`
  (2 s) measured from the moment `Finalize` started, so the worst case is ~2.5 s
  from `m.quit` whatever the backlog was. Backlogs are DISCARDED and the finals
  jump the queue: a subscriber 1,024 events behind does not need those events,
  it needs the answer. **So nothing that must arrive may be PUBLISHED on the
  way out.** The render that decides to quit stores its events in
  `m.lastWords` instead, and `shutdownSocket` hands them to `Finalize` as the
  first finals, ahead of `results`. Publishing them, then closing `m.quit`, lost
  the final `awaiting_input` snapshot whenever the subscriber's writer had not
  reached it: issue #2 again, red on macOS CI as
  `TestControllerSnapshotReachesAwaitingInput` and pinned by
  `TestQuittingRendersEventsReachSubscribersAheadOfResults`. A `Session` opened after `Finalize` gets its aggregate and
  the finals on its own `lateDeadline` clock, because the teardown it missed is
  already over.

### Streaming invariants (`mux/stream.go`, `mux/frame.go`)

- **Until something watches a pane, streaming costs nothing measurable.** The
  hook in `readLoop` is one atomic increment and one atomic nil load
  (`Pane.noteOutputLocked`), under the `p.mu` the read loop already holds — no
  allocation, no second lock, no branch that touches the screen.
  `TestReadLoopHookIsAllocationFree` pins it at zero. A pane with no watcher has
  NO framer goroutine at all (property N2, `framerCount()`); the first watcher
  starts one and the last to leave stops it.

- **The framer is WAKE-DRIVEN, not polled, and the tick's early return must stay
  allocation-free.** A wake is a non-blocking send into a cap-1 channel, so a
  thousand writes between two frames coalesce into one. `TestIdleWatchedPaneCostsNothing`
  pins a watched-but-idle tick at zero allocations and zero frames. A 15 fps
  poll over eight watched panes would diff 120 screens a second forever.

- **A DEFERRED offer must be remembered, because nothing else remembers it.**
  `tick` advances `fr.lastGen` as soon as it reads the screen and folds the
  change into the SHARED shadow, so the next wake finds an unchanged generation
  and, past that, a diff with no rows in it. If the pane then goes quiet there
  is no further generation to bring the work back. `framer.deferred` plus
  `paneWatcher.pending` is what survives that, and `retryDeferred` is the only
  thing that ever comes back for it. The symptom was worst in NOTIFY mode, whose
  limit is a whole second: a client subscribed, the pane changed a few hundred
  milliseconds later and then fell silent, and the `changed` was dropped for
  good — a client sitting on a screen it believed was current, which is the one
  failure a notification channel exists to prevent. Found by
  `test/rc/case4-mcp.ts`, pinned by
  `TestNotifyModeDoesNotDropTheChangeItRateLimited`.

- **`paneWatcher.tooSoon` is the ONE place the two modes' rate limits are
  written down.** Frames mode is bounded by its own fps; notify mode by
  `notifyMinInterval` (one second), because a `changed` costs the client a whole
  read of the pane and thirty of them a second is not a notification, it is a
  poll with extra steps. They used to be stated twice — an fps check in the tick
  loop and a second, longer check inside `offerChanged` — and the second one
  silently swallowed work the first had already let through.

- **`w.dirty` is per watcher and the shadow is shared.** A row is diffed once,
  by whichever tick saw it, and copied into the shadow; a watcher whose frame
  rate made it skip that tick would lose the row forever if the framer did not
  remember, PER WATCHER, which rows it still owes. Rows are encoded from the
  shadow when they are actually offered, so a slow watcher receives the row as
  it is NOW rather than as it was when it changed.

- **A keyframe is every row; a delta replaces whole rows.** `key: true` means
  the client clears first and then has a complete screen with no memory of what
  came before, which is why a second watcher joining, a resize, an alt-screen
  switch and an explicit `resync` all force one — a client cannot apply row
  deltas across a geometry change. `pendingKey` forces it for EVERYONE watching
  the pane: a keyframe is a correct frame for a watcher that only needed a
  delta, and one shared full frame is cheaper than maintaining two encodings of
  one screen.

- **A frame is not only its rows.** Moving the cursor, hiding it (DECTCEM),
  scrolling back locally and filling the history ring all change what a client
  draws without changing a cell, so the comparison is against the WHOLE
  `FrameHeader` and a header-only frame is a legitimate frame. Second-guessing
  that in `offerFrame` is what made the cursor invisible to every viewer.

- **The stream shows the LIVE screen whatever the local human scrolled to.**
  `viewRow(0, …)`, always; `scrolled` in the header is how a client learns the
  person at the keyboard is looking at something else. Two viewers must not
  fight over one viewport.

- **The watch reply and the first frame are ordered by a SLOT, not by luck.** A
  `watch` creates an INACTIVE slot; `replyAndActivate` queues the reply and
  activates the slot in one `sub.mu` acquisition. So no frame can precede the
  reply that created it, on any transport — a client sizes itself from the reply
  and clears for the keyframe, and a frame arriving first would be applied to a
  screen of unknown dimensions. `pane_closed` clears the slots and refuses a
  concurrent `Offer`, which is why a picture of a pane can never arrive after
  the news that it is gone.

- **Everything the framer reads from the pane it reads under `p.mu` and nothing
  else — never `treeMu`.** It diffs against its shadow, copies the differing
  rows, and releases the lock; the JSON encoding happens afterwards, unlocked,
  from the shadow. A 24-row encode sitting between the read loop and its next
  byte is a stalled child. Lock order: `streamMu -> fr.mu -> sub.mu`, and
  nothing here takes `treeMu` while holding any of them.

### Transport invariants (`transport/`, `auth/`)

- **A token ALWAYS exists once magmux listens.** It comes from `MAGMUX_TOKEN`,
  from `--token-file`, or it is generated and written to
  `{sockdir}/magmux-{id}.token` at 0600. There is no "no token" mode, and there
  is deliberately no `--token` flag: a value on a command line is in every `ps`
  listing on the machine. A pane is a shell, so this is remote code execution
  and there is no such thing as an unauthenticated convenience mode.

- **The ORDER in `mux/remote.go` is a security order.** Tokens resolved and the
  generated one written; the TLS pair loaded; the insecure-bind warning printed;
  and only THEN the listener binds. So an accepting port implies a final token
  file at its final name with its final contents — which is the readiness signal
  every harness uses (`test/rc/harness.ts` reads the token off disk, exactly as
  an operator does). Every failure before the bind takes the generated token file
  with it: a file naming a credential for a port nothing is listening on is
  litter that looks like a secret.

- **Comparison is over SHA-256 digests with `subtle.ConstantTimeCompare`, and
  BOTH candidates are compared before either result is read.** Otherwise the
  time, or the branch, says which of the two tokens was closer.

- **A token file is refused unless it is a regular file, owned by this euid,
  with no group or other bit set.** A token another user can read is not a
  secret, and a symlink is somebody else's file. The same rule covers Firebase's
  `commands.keyFile`, which gets the credential treatment and not the config
  treatment.

- **The view token is never generated.** A read-only capability that appears by
  itself is a capability nobody is tracking. It must also differ from the
  session token: a read-only credential that is also the full one grants nothing
  and hides that it does not, so magmux refuses to start.

- **Every refusal is an HTTP STATUS, decided BEFORE any upgrade.** No WebSocket
  close code ever carries an auth failure — a browser cannot read one reliably,
  and a client that has to upgrade in order to learn it was unauthorised has
  already been given a connection. Same for `/v1/events`: once the 200 is out
  there is no way left to say no, so every check happens above it.

- **The raw token never appears in a URL.** EventSource and a browser WebSocket
  cannot set a header, so they present a single-use 30-second TICKET minted by
  an authenticated `POST /v1/tickets`. `ticketAllowed` is an allow-list of
  exactly those two endpoints, not a flag, because a ticket travels where it
  gets logged. A ticket inherits its minter's kind, so it is never a way up; a
  spent, expired and never-existed ticket are one answer, so the set is not
  enumerable. The WebSocket's other channel is the subprotocol
  `magmux.auth.<token>`, and magmux echoes `magmux.v1` and NEVER the auth entry
  — echoing it would put the token in a response header and therefore in every
  proxy log on the way back.

- **Origin is checked against `--allow-origin` or the request's own host, and
  Host is checked on a loopback bind.** That second one is what stops a page on
  the internet driving a magmux on a developer's laptop through DNS rebinding.
  Neither is authentication; both are there because the browser will happily
  attach a credential the user did not mean to spend.

- **`--listen` on a non-loopback address without TLS prints a loud, unconditional
  warning and keeps going.** A Tailscale or WireGuard interface is a legitimate
  place to bind and magmux cannot tell one from a coffee-shop LAN. It is a
  warning rather than a refusal for that reason, and it says the true thing: the
  token and every keystroke cross the network in clear text, and a pane is a
  shell.

- **`StatusFor` is the ONE protocol-code → HTTP-status map.** The hub speaks
  magmux's vocabulary and has no opinion about HTTP; the socket has no statuses
  at all. A second mapping in a second adapter means the same failure answered
  409 on one transport and 400 on another. The body always carries BOTH the code
  and the message, because 409 covers six codes and a client branching on the
  status alone could not tell "the pane is dead" from "the pane is the control
  panel", or either from "the input box did not take what was typed".

- **`http.Server.ErrorLog` must never reach stderr.** A TLS handshake against a
  plain port, or a client that wrote garbage, becomes a log line — and magmux may
  be holding a raw-mode terminal with an alternate screen on it, where a stray
  line corrupts the frame with no way to repaint it. `debugWriter` resolves
  `dbgFile` at WRITE time, because the `http.Server` is built before `init()`
  opens it and a logger bound at construction would be bound to nil forever.

- **Pane env drops every secret.** `MAGMUX_TOKEN`, `MAGMUX_VIEW_TOKEN`,
  `MAGMUX_PLUGIN_TOKEN`, `MAGMUX_PLUGIN_ID` and `MAGMUX_FIREBASE` are removed
  from `os.Environ()` before the appends, so a shell in a pane cannot read the
  credential that would let it drive every other pane. `cfg.Env` can still set
  them explicitly, which is how a plugin's own child gets its token.
  `TestPaneEnvCarriesNoSecrets` sits beside `TestChildIsToldTheResolvedTheme`.

### Plugin invariants (`plugin/`, `mux/controller_plugin.go`)

- **A plugin is a separate process on the ORDINARY socket that does one extra
  thing: it registers.** From that moment its ops are in the op table as
  `<plugin>.<op>` and every transport can call them — `call`,
  `POST /v1/ops/{name}`, a WebSocket message, an MCP dynamic tool
  (`<plugin>__<op>`) or a signed Firebase command — with no code in magmux that
  knows what the plugin does. Adding a per-transport case for plugin ops would
  be four places to forget one.

- **Nothing in `plugin/` imports the multiplexer.** A pane, a screen, a
  controller and the layout lock are all behind two callbacks
  (`Config.Snapshot`, `Config.OnExit`), which is what lets the whole host be
  tested against a bare hub with no terminal — and what makes the
  import-direction guard mean something.

- **Registration is AUTHENTICATED; everything else a plugin claims is CHECKED.**
  A plugin magmux spawned proves itself with the one-time token magmux put in
  its environment; one an operator ran by hand proves itself with the session's
  token. After that, the pane it reports on and the events it emits are checked
  against what it registered, because the socket's only access control is the
  filesystem and anything with a file descriptor can send these bytes. A
  snapshot for a pane the plugin does not own is `forbidden`
  (`TestPluginSelfOpenPaneNeedsRegistration`).

- **`controller:"self"` is resolved from the REGISTRATION, never from the
  message.** A plugin claims a pane by BEING one: `open_pane` with
  `controller:"self"` means "the plugin on THIS connection", so there is no
  string a client could send to claim somebody else's pane. The claim happens at
  OPEN, atomically with the pane existing, which is why there is no window in
  which a pane is live and unowned.

- **A plugin's death is announced in the order a client can act on.** `ops` are
  unregistered first, then `ops_changed`, then `plugin_exited` — so a client
  that reacts to the exit by re-fetching `ops` cannot see the dead plugin's ops
  again. Calls in flight become `plugin_gone` (HTTP 502: magmux is the gateway
  and the plugin is the upstream), a plugin that hangs is cancelled and reported
  as `timeout`, and no plugin process is left orphaned.

- **A plugin-observed pane weakens "a pilot cannot fabricate completion", and
  the panel says so.** The plugin is the observer for panes it claimed, and its
  `awaiting_input` is a claim about a session magmux is not itself following —
  reconciled with the terminal's own idle signals by the same
  `applyTerminalIdle` every controller goes through. The panel labels such a
  pane with the plugin that owns it (`controller: "plugin:<name>"`), because
  "who said this session was done" must stay answerable.

### Firebase invariants (`transport/firebase/`)

- **A mirror is not a terminal.** Frames are last in the priority order, 2 fps
  by default, and the FIRST thing cut when the byte budget runs out; state and
  meta are shed only after them. Its peer is a DATABASE — no connection to
  close, no back-pressure to feel, no reader to block — so every bound a socket
  gets for free is built by hand here: a 500 ms flush tick, a token-bucket byte
  budget, that priority order, and a heartbeat that lets a reader tell a live
  session from a killed one. Anyone who needs the real screen watches over
  WebSocket.

- **The host predicate comes BEFORE the credential.** A service-account token is
  admin on the whole database, so it must never be presented to a host that only
  LOOKS like Firebase. `IsDatabaseURL` is an exact-label match (`evil.com`,
  `x.firebaseio.com.evil.com`, a userinfo section, plain `http`, a non-443 port
  are all refused) run before any authenticated I/O, and the SAME predicate
  guards the `Authorization` header across a redirect — Go strips it on a
  cross-host 307, and re-adding it unconditionally would hand the token to
  whoever answered.

- **The command defence is TWO layers, and either one alone fails open.**
  (1) The shipped RULES (`examples/firebase/database.rules.json`) refuse a write
  from a uid that is not in the mirrored owner list, and pin `uid === auth.uid`,
  so a forged command never lands and magmux never sees it — that is the layer
  that survives magmux being wrong. (2) MAGMUX refuses a bad HMAC from a real
  owner, plus the timestamp skew, the nonce, the op allowlist and the rest of
  (a)-(f) — that is the layer that survives the DATABASE being wrong: a stolen
  session, a mis-set rule, a compromised console. `test/rc/case3-firebase.ts`
  proves both on the real rules engine, and asserts that nothing from the
  refused command reached a PTY.

- **The owner list is mirrored ABOVE the session, not inside it.** The rules have
  to resolve an owner before they know which session a write is for, and a
  session-scoped owner list would let a forged session define its own owners.

- **A command runs AT MOST once.** Before any op that is not class read, magmux
  writes a durable `claimed` result and WAITS for RTDB to acknowledge it. A
  crash after the claim leaves a record that reads "outcome unknown, and it will
  never run again", which is the honest answer; a crash before it leaves a
  command that was never claimed and never ran. Across a restart nothing replays
  at all, because `sid` carries the process start time and the new session
  listens on a different path. `TestCommandClaimPrecedesSideEffect` is the
  ordering; the claim-then-run rule is why the side effect can never be the
  thing that happens twice.

- **The canonical string has `args` LAST, and `args` is signed as the RAW JSON
  STRING on the wire.** `args` is the only field whose content is
  attacker-chosen and unbounded, so a newline inside it cannot shift a later
  field into a different position. Signing a re-encoding of the parsed value
  would mean signing one spelling and verifying another. `sigPrefix`
  (`magmux.cmd.v1`) versions the whole meaning, because a key is a long-lived
  secret and the canonical string is the only thing that gives it meaning.
  `examples/firebase/hmac-vector.json` is the committed vector, and any client
  that signs must reproduce it — `test/rc/emulator.ts` checks itself against it
  before it signs anything, precisely so a harness bug cannot look like a magmux
  bug.

- **RTDB KEYS CANNOT CONTAIN `.` `$` `#` `[` `]` `/`, so every free-form payload
  is stored as a JSON STRING.** An op's schema can hold `$ref`, a plugin's event
  data is whatever the plugin says, and an op's result is whatever the op
  returns; all three travel as strings, so no plugin can make the mirror
  unwritable by naming a key with a dollar in it. An op NAME becomes a key
  through `opKey`, which reuses MCP's `<plugin>__<op>` spelling rather than
  inventing a second mapping. Row keys are `r0..rN` and event keys are
  `e000000000042`, never arrays: RTDB turns a contiguous integer-keyed object
  into a JSON array on read, which silently changes a client's parse the moment
  a row goes missing.

- **The emulator case is gated and is never weakened to make it run.**
  `MAGMUX_FIREBASE_EMULATOR=1`, firebase-tools and a JDK 21+. It is the only
  place three assumptions are TESTED rather than asserted: that
  `Authorization: Bearer owner` really is the emulator's admin bypass (undocumented;
  the source is firebase-tools 15.19.1, `lib/emulator/hubExport.js:152-157`),
  that the shipped rules really do refuse a non-owner on the real rules engine,
  and that a `$ref` schema really does mirror.

## Dependencies

Go, the root module — exactly four, held by `cmd/magmux/deps_test.go`
(`TestDependencySetIsExactlyWhatWasDecided`, G10's host half):

- `golang.org/x/sys` (PTY ioctls) and `golang.org/x/term` (raw mode);
- `github.com/MadAppGang/magmux/claudestate` — the observation library, a
  nested module of this repository, required BY VERSION (a pseudo-version of
  the last commit touching `claudestate/` until its first tag; see Release).
  `TestClaudestateIsRequiredAndResolvable` keeps the requirement honest;
- `github.com/fsnotify/fsnotify`, now `// indirect`: only the library's
  `watch` package imports it, and no file of it that builds on darwin. The
  root pin holds it to the version `claudestate/go.mod` requires, so the
  measurements below are of the version magmux links on linux.

The library has its own pin (`claudestate/internal/audit`'s G10): fsnotify
and its `golang.org/x/sys` and nothing else, with fsnotify imported only by
`watch/`. The terminal core itself stays third-party-free — the control
panel is raw ANSI written through the pane's own VT parser rather than a TUI
library, which is what keeps that true.

The zero-third-party rule was lifted once, deliberately, for fsnotify. The
records the library watches are rewritten IN PLACE rather than replaced by a
rename, so the event that matters is a write to a file that is already in a
watched directory. inotify reports it through the watch on the directory.
kqueue does **not**: there a watch on a directory fires only when a name in it
is added, removed or renamed, so every entry needs a descriptor of its own.
fsnotify's kqueue backend opens those too, but it leaks descriptors and can
hang the process (below). So on darwin the library uses its own backend,
`claudestate/watch/backend_darwin.go`, and links no fsnotify.

These tests hold it, all in the library:
`TestAnInPlaceRewriteOfARecordInTheArmedSpineIsOneEvent` holds the in-place
write for the backend of each system, and `TestFsnotifySeesInPlaceWrites`
(G11) for fsnotify itself. The alternative is a watcher that goes silent with
no error anywhere. `TestStopClosesEveryWatchedDescriptor` and
`TestReleaseClosesEveryWatchedDescriptor` count the descriptors open on each
watched file. `TestWatchDoesNotUseFsnotifyOnDarwin` keeps fsnotify out of the
darwin build. The library's pin test fails if its fsnotify version drifts from
the one the regression tests name; the root's fails if a fifth module appears,
or if the root links a different fsnotify from the library's.

- **fsnotify's kqueue backend shares its descriptors between two goroutines,
  and no order of its public calls is safe.** Measured on v1.9.0.
  *It leaks.* `Close` marks the watcher closed first, so its own `Remove`
  calls do nothing, and every watched directory and file stays open: 1200 of
  1200 start/stop cycles. Draining `Events` until it closes does NOT release
  them. It only waits for the reader goroutine, which closes the kqueue and
  its pipe. The lowest free descriptor number does not show the leak either,
  because a leaked file can sit above it: count by device and inode.
  *It can hang.* `Remove` closes a descriptor on the caller's goroutine, while
  the reader registers every entry of a changed directory again. A
  registration holds a reference to the open file. One that lands after the
  close has dropped the descriptor's registrations makes `close(2)` wait for
  ever: no signal ends the thread, and the process cannot exit. Measured on
  GitHub's macOS runners: releasing a directory right after a file was created
  in it, with the watcher running, hung in 6 of 6 jobs, after 69 to 1265
  cycles. `Remove` before `Close` can hang; `Close` before `Remove` leaks.

- **So in `backend_darwin.go` ONE goroutine owns every descriptor.** It does
  every open, every registration, every read of the kqueue and every close;
  callers send it commands and wait. A descriptor is registered once, right
  after it was opened, and a path that is already watched is compared, never
  registered again. A watch ends with a plain close. Never touch a watched
  descriptor from a second goroutine, not even to close it. The cost is one
  descriptor per directory ENTRY, against a macOS soft `RLIMIT_NOFILE` of 256
  in a process that already holds a descriptor per PTY. The failure all this
  prevents is not a slow watcher: it is magmux failing to open something else
  entirely, much later, for no visible reason, or never exiting.

The pilot is separate and out-of-process by design: it is TypeScript
(`@earendil-works/pi-coding-agent`, run with bun), talks to magmux only over
the documented socket, and nothing in the Go binary depends on it.

## Release

**A claudestate change reaches a magmux release only through a library tag.**
The root pins claudestate at a tag, and `.github/workflows/release.yml`
REFUSES to release while the pin is a pseudo-version ("Refuse a release that
pins claudestate at a pseudo-version"). So a release that needs a library
change starts with, in order:

1. Merge the library change to main with a MERGE commit, so the commit the
   root may have pinned while it was in review stays an ancestor of main.
2. Tag that merge commit and push the tag as an explicit ref:
   `git tag -a claudestate/vX.Y.Z -m "..." <merge-sha>`, then
   `git push origin refs/tags/claudestate/vX.Y.Z`. The release workflow's `v*`
   trigger never fires on it: `*` does not match `/`.
3. Warm the module proxy so the tag resolves for everyone:
   `GOPROXY=https://proxy.golang.org GOWORK=off go list -m github.com/MadAppGang/magmux/claudestate@vX.Y.Z`.
4. Bump the root on the release-prep branch:
   `GOWORK=off go get github.com/MadAppGang/magmux/claudestate@vX.Y.Z`,
   `GOWORK=off go mod tidy`, and `go -C demo/rc/driver mod tidy`; only then
   follow the steps below. CI's "Pin is current" ignores a tagged pin; the
   release gate owns that case.

The first was `claudestate/v0.1.0`, on 9888bab, pinned by the root from magmux 0.20.0.

The release workflow also pins GoReleaser's own tag view to the `v*` family
(`GORELEASER_CURRENT_TAG` / `GORELEASER_PREVIOUS_TAG`), so a `claudestate/v*`
tag between two releases can never become the "previous tag" a changelog is
diffed against.

Uses GoReleaser. To release:

1. **Add the `## [X.Y.Z]` section to `CHANGELOG.md` first.** The release job
   extracts that section and passes it to GoReleaser as `--release-notes`, and
   it FAILS if the section is missing. That is deliberate: an empty notes file
   would publish an unreadable release and nothing downstream would report it,
   whereas a failed job is visible and re-runnable once the entry is added.
   The tag must already be pushed for the job to run, so the cost of forgetting
   is a re-run, not a burned version.
2. Tag the MERGE commit: `git tag -a v0.1.0 -m "..." <merge-sha>`
3. Push the tag as an explicit ref: `git push origin refs/tags/v0.1.0` —
   never `--tags`, which pushes every local tag the machine has accumulated.
4. CI builds binaries for darwin/linux (arm64/amd64)
5. GoReleaser creates the GitHub Release + updates the Homebrew formula

There is no version string to edit anywhere: `.goreleaser.yml` injects it at
build time via `-X github.com/MadAppGang/magmux/buildinfo.Version={{.Version}}`
(from `./cmd/magmux`), so **the tag is the version**.
`magmux --version` on a snapshot build reports `X.Y.Z-SNAPSHOT-<sha>`, which is
how to tell a real release binary from a local one.

Homebrew ships a CASK, not a formula, since v0.12.0. `goreleaser check` is
clean — no deprecated keys remain, so it CAN now be used as a CI gate.

The move was not a rename. It changed the artifact and its location in the tap
(`Formula/magmux.rb` -> `Casks/magmux.rb`), and three things in
`MadAppGang/homebrew-tap` had to change together: the cask was added, the old
formula deleted, and `tap_migrations.json` added mapping `magmux` to
`madappgang/tap` so an existing `brew upgrade` finds the cask instead of
silently finding nothing. GoReleaser writes the cask on each release; it does
NOT maintain the other two, so they are one-time state that lives in the tap
repo and not here.

Two consequences worth knowing before touching this again:

- **The `postflight` quarantine hook is load-bearing, and it is the cask's
  fault, not Go's or macOS's.** Homebrew quarantines whatever it downloads —
  the cached tarball carries `com.apple.quarantine` before extraction — and
  CASKS then propagate it onto the payload (`Quarantine.propagate`,
  `cask/download.rb:129`), which formulas never do; every call site is under
  `cask/`. Gatekeeper enforces the attribute on any Mach-O executable, `.app`
  bundle or not, and refuses it because the binary is unsigned. Measured, not
  assumed: installing the cask without the hook leaves the attribute set, and
  `magmux --version` prints nothing and exits while `brew install` still
  reports success. The permanent fix is signing + notarizing in CI, which
  needs a paid Apple Developer account; until then the hook is the whole of
  the mitigation. Homebrew warns that `postflight` is
  deprecated in favour of `postflight_steps`; that string comes from
  GoReleaser's template, so it is theirs to fix, and a visible warning is the
  better half of that trade.
- **Casks have no `test` stanza, so `brew test magmux` is gone.** The formula
  ran `magmux --version` and its test was itself the subject of a fixed bug.
  Nothing now checks the published binary from Homebrew's side — **and nothing
  checks it from ours.** `.github/workflows/release.yml` extracts the changelog
  section and runs GoReleaser; no published artifact is ever downloaded or
  executed. A binary that cannot start would ship with every check green. This
  said the opposite until v0.13.0, when a release review read the workflow and
  found the smoke test it named had never existed.

## VT Parser Coverage

Covers ~95% of tmux's escape sequences. See the gap analysis in the research docs. Key sequences handled:

- CSI: A-H (cursor), J/K (erase), L/M (lines), P/@ (chars), S/T (scroll), m (SGR), r (scroll region), n (DSR)
- ESC: 7/8 (cursor save/restore), D/M/E (index), c (reset), (0/(B (charset)
- DEC modes: 1049/47/1047 (alt screen), 2004 (bracketed paste), 1004 (focus), 1000/1002/1006 (mouse)
- SGR: 0-9, 21-29, 30-49, 53/55, 90-107, 38/48;5;N, 38/48;2;R;G;B
