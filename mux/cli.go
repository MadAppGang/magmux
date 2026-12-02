package mux

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/MadAppGang/magmux/auth"
	"github.com/MadAppGang/magmux/buildinfo"
	"github.com/MadAppGang/magmux/claudestate/proclive"
	"github.com/MadAppGang/magmux/sockdir"
	"github.com/MadAppGang/magmux/theme"
	"github.com/MadAppGang/magmux/transport/firebase"
)

// ── Main ──────────────────────────────────────────────────────────────────────

// getUserShell returns the user's preferred shell (matching MTM's getshell())
func getUserShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

// Main is the whole magmux process after the cmd/magmux shim: it takes the
// command-line arguments without the program name and returns the exit
// status. Most failure paths still call os.Exit themselves.
func Main(args []string) int {
	// `magmux mcp` never reaches here: cmd/magmux dispatches it to package mcp
	// as its first statement, before this --version/--help scan could claim a
	// --help meant for `magmux mcp`.

	// Handle --version / -v / --help / -h first pass
	for _, arg := range args {
		if arg == "--version" || arg == "-v" {
			fmt.Printf("magmux %s (%s)\n", buildinfo.Version, buildinfo.Commit)
			os.Exit(0)
		}
		if arg == "--help" || arg == "-h" {
			fmt.Println("magmux — Minimal Go Terminal Multiplexer")
			fmt.Printf("Version: %s (%s)\n\n", buildinfo.Version, buildinfo.Commit)
			fmt.Println("Usage: magmux [options]")
			fmt.Println("       magmux -e 'command1' -e 'command2'")
			fmt.Println("       magmux -e 'bun test' --label tests -e 'bun dev' --label server")
			fmt.Println("       magmux -g gridfile.txt")
			fmt.Println()
			fmt.Println("Subcommands (each has its own --help):")
			fmt.Println("  mcp       run magmux as an MCP server over stdio")
			fmt.Println("  agents    what every Claude Code session on this machine is doing")
			fmt.Println()
			fmt.Println("Options:")
			fmt.Println("  -g FILE   Grid file (one command per line, overrides -e)")
			fmt.Println("  -e CMD    Run CMD in a pane (can be repeated)")
			fmt.Println("            Every pane needs at least 3 rows and 20 columns; magmux refuses")
			fmt.Println("            a layout that cannot give every pane that much (about 12 panes")
			fmt.Println("            on an 80x24 terminal). -c costs one of them.")
			fmt.Println("  --label NAME  Name the pane the PRECEDING -e created. Echoed back in")
			fmt.Println("            `list`, `results` and live `snapshot` events, so a client can")
			fmt.Println("            address panes by name instead of by index. Ignored with a")
			fmt.Println("            message if no -e precedes it, and dropped by -g.")
			fmt.Println("  --controller NAME  Declare every -e and -g pane a NAME pane, whatever its")
			fmt.Println("            command is (never the control panel). The one NAME is claude-code:")
			fmt.Println("            the pane gets the Claude controller and its input is gated, which")
			fmt.Println("            is how a wrapper that runs claude itself (claudish) is driven")
			fmt.Println("            safely. Anywhere on the line; the last one wins. A grid that")
			fmt.Println("            mixes shells with Claude panes gates the shells too: declare per")
			fmt.Println("            pane with open_pane {\"controller\":\"claude-code\"} instead.")
			fmt.Println("            Claude panes run in normal editor mode; a declared wrapper must")
			fmt.Println("            force that itself (see Controlled Sessions below).")
			fmt.Println("  --session-id ID  With --controller claude-code and exactly one -e: the")
			fmt.Println("            Claude Code session that pane runs. The controller tails exactly")
			fmt.Println("            ID.jsonl (found under CLAUDE_CONFIG_DIR, else ~/.claude) and never")
			fmt.Println("            guesses a transcript; `list` echoes it as sessionId, bound:named.")
			fmt.Println("  --transcript PATH  The same, naming the transcript's absolute path; its")
			fmt.Println("            name must be ID.jsonl when both are given.")
			fmt.Println("  -w        Auto-exit when all panes are done (dead or idle)")
			fmt.Println("            Needs at least one -e/-g pane. `magmux -w` with no command runs")
			fmt.Println("            the default shell layout and never auto-exits, and so does")
			fmt.Println("            `magmux -w -c` with no -e (the panel is not a session); end")
			fmt.Println("            either with kill -TERM.")
			fmt.Println("  --headless    Run with no terminal: no raw mode, no alternate screen, and")
			fmt.Println("            not one byte on stdout. The socket is the whole interface — read")
			fmt.Println("            `results` for the outcome. Turned on automatically when stdin is")
			fmt.Println("            not a terminal, so `magmux -w -e CMD < /dev/null` just works.")
			fmt.Println("            Geometry comes from COLUMNS/LINES, else 80x24.")
			fmt.Println("  -c        Start with the control panel visible (it always exists;")
			fmt.Println("            without -c it starts hidden — Ctrl-G p reveals it)")
			fmt.Println("  --no-status   Start with the status bar hidden (Ctrl-G s toggles)")
			fmt.Println("  --no-idle-done  Manual mode: an idle pane is a resting session, not a")
			fmt.Println("            finished one. No ✓ DONE overlay, the counter keeps saying")
			fmt.Println("            running, and -w waits for the process to exit rather than")
			fmt.Println("            for a turn to end. Idle is still REPORTED on the socket, so")
			fmt.Println("            controllers are unaffected. Typing into an idle pane works")
			fmt.Println("            with or without this flag.")
			fmt.Println("  -x SECS   Close SECS after a pilot finishes (default: wait for a keypress)")
			fmt.Println("  --id NAME Bind magmux-NAME.sock instead of the pid socket ([A-Za-z0-9_-],")
			fmt.Println("            max 64, not all digits — an all-digit name is ambiguous with")
			fmt.Println("            a pid socket and the startup reaper could remove it)")
			fmt.Println("  --sock-dir DIR  Bind the IPC socket in DIR instead of /tmp, at any depth.")
			fmt.Println("            Fatal if DIR is missing, is not a directory or is not")
			fmt.Println("            writable: magmux exits 1 with the reason on stderr.")
			fmt.Println("  --listen ADDR  Also serve HTTP, WebSocket and server-sent events on ADDR")
			fmt.Println("            (e.g. 127.0.0.1:7777 or :7777). A pane is a shell, so this is")
			fmt.Println("            remote code execution: it is always protected by a bearer token,")
			fmt.Println("            and binding anything but loopback without --tls-cert prints a")
			fmt.Println("            warning. Endpoints: /v1/capabilities /v1/ops /v1/panes")
			fmt.Println("            /v1/ops/{name} /v1/panes/{n}/screen /v1/tickets /v1/events /v1/ws")
			fmt.Println("  --token-file PATH  Read the token from PATH instead of generating one.")
			fmt.Println("            It must be a regular file, owned by you, mode 0600. magmux never")
			fmt.Println("            creates or deletes it. With neither this nor MAGMUX_TOKEN, magmux")
			fmt.Println("            generates a token into {sock-dir}/magmux-{id}.token (0600) before")
			fmt.Println("            the port accepts, and removes it at exit.")
			fmt.Println("  --view-token-file PATH  A second, READ-ONLY token. It may call read-class")
			fmt.Println("            built-in ops and watch panes, and nothing else — no send, no")
			fmt.Println("            input, no open_pane. Never generated: with no view token, viewers")
			fmt.Println("            are simply disabled.")
			fmt.Println("  --view-op plugin.op  Also let the view token call one plugin op. Repeatable.")
			fmt.Println("            The name must be fully qualified; anything else is ignored with a")
			fmt.Println("            message, because ignoring a grant can only ever narrow access.")
			fmt.Println("  --view-sock  Also bind a READ-ONLY socket, {sock-dir}/magmux-{id}.view,")
			fmt.Println("            beside the control socket. A client on it gets what the view token")
			fmt.Println("            gets: read-class built-in ops, watch, and --view-op grants. Anything")
			fmt.Println("            else is refused with code forbidden, reason read_only. No token.")
			fmt.Println("  --tls-cert FILE / --tls-key FILE  Serve https/wss. Both or neither.")
			fmt.Println("  --plugin CMD  Run CMD as a plugin and let it add its own ops. Repeatable.")
			fmt.Println("            It is started through the shell with MAGMUX_SOCK, MAGMUX_PLUGIN_ID")
			fmt.Println("            and a one-time MAGMUX_PLUGIN_TOKEN in its environment; it registers")
			fmt.Println("            over the socket, and its ops appear as plugin.op in `ops` and on")
			fmt.Println("            every transport. Its stdout and stderr go to")
			fmt.Println("            {sock-dir}/magmux-{id}.plugin-{name}.log, never to the terminal.")
			fmt.Println("            A plugin that fails to start is reported and skipped, not fatal.")
			fmt.Println("  --firebase FILE  Mirror the session into a Firebase Realtime Database")
			fmt.Println("            described by FILE (JSON). Pane meta, controller state, a frame")
			fmt.Println("            at 2 fps and a ring of events are written from one flusher every")
			fmt.Println("            500ms, under a byte budget that sheds frames first. It is a")
			fmt.Println("            mirror, not a remote terminal — use --listen for that.")
			fmt.Println("            Inbound commands are OFF unless the file turns them on, and")
			fmt.Println("            then every one needs an owner uid AND an HMAC signature.")
			fmt.Println("            See examples/firebase/ for the config, the rules and a vector.")
			fmt.Println("  --allow-origin ORIGIN  Allow a browser origin (exact scheme://host[:port]).")
			fmt.Println("            Repeatable. Only these origins get CORS headers; a request from")
			fmt.Println("            any other origin is refused 403, and an absent Origin is allowed.")
			fmt.Println("  --theme MODE  light | dark | auto (default: auto). Resolution order:")
			fmt.Println("            --theme, MAGMUX_THEME, TERM_THEME, OSC 11 probe (interactive")
			fmt.Println("            tty only), COLORFGBG, then dark. auto means \"no opinion here\":")
			fmt.Println("            no CLI value forces the probe over a set MAGMUX_THEME; unset")
			fmt.Println("            the variable instead.")
			fmt.Println("  -v        Show version")
			fmt.Println("  -h        Show this help")
			fmt.Println()
			fmt.Println("Grid file format:")
			fmt.Println("  # Lines starting with # are comments")
			fmt.Println("  # Blank lines are skipped")
			fmt.Println("  echo 'hello world'")
			fmt.Println("  sleep 5 && echo done")
			fmt.Println()
			fmt.Println("Controls:")
			fmt.Println("  Ctrl-G q      Quit (always)")
			fmt.Println("  ↑/↓ PgUp/PgDn Scroll the control panel (when focused); wheel works anywhere")
			fmt.Println("  End / G       Control panel: resume following the newest exchange")
			fmt.Println("  q / Esc       Quit (grid mode, once every pane's process has exited)")
			fmt.Println("                A pane that is merely idle still takes your keystrokes:")
			fmt.Println("                typing into a finished turn is how you drive it by hand.")
			fmt.Println("  Ctrl-G Tab    Switch focus to next pane")
			fmt.Println("  Ctrl-G p      Show / hide the control panel (keeps its history)")
			fmt.Println("  Ctrl-G a      Show the control panel on its attention view (MAGMUX_AGENTS);")
			fmt.Println("                v on the focused panel switches between its two views")
			fmt.Println("  Ctrl-G s      Show / hide the status bar")
			fmt.Println("  Ctrl-G r      Return to the terminal's size after a client resize")
			fmt.Println("  Ctrl-G [      Scroll the focused pane back through its scrollback.")
			fmt.Println("                Then k/j ↑/↓ PgUp/PgDn g/G move, q / Enter / Esc go live.")
			fmt.Println("                Alternate-screen panes (Claude Code, vim, htop) keep none.")
			fmt.Println("  Mouse wheel   Scroll a non-alt pane's scrollback; forwarded to TUIs")
			fmt.Println("  Mouse click   Switch focus to clicked pane")
			fmt.Println("  Mouse drag    Select text (auto-copies to clipboard)")
			fmt.Println()
			fmt.Println("IPC Socket:")
			fmt.Println("  /tmp/magmux-{pid}.sock — JSON line protocol")
			fmt.Println("  /tmp/magmux-{name}.sock with --id NAME (known before magmux starts)")
			fmt.Println("  --sock-dir DIR / MAGMUX_SOCK_DIR move the directory; /tmp is the default.")
			fmt.Println("  An unusable directory, or a socket that cannot be bound, exits 1.")
			fmt.Println("  Env var MAGMUX_SOCK exported to child processes")
			fmt.Println()
			fmt.Println("  On startup magmux removes sockets in that directory whose owning")
			fmt.Println("  process is gone — the only recovery from a SIGKILL, a crash or a")
			fmt.Println("  power loss, none of which run the normal teardown. It only ever")
			fmt.Println("  removes a pid-named socket whose pid it can prove is dead, so a")
			fmt.Println("  --id socket and a running session are both left alone.")
			fmt.Println()
			fmt.Println("Agent Status Monitoring:")
			fmt.Println("  Send agent hook events via IPC socket:")
			fmt.Println("  {\"type\":\"agent\",\"pane\":0,\"event\":\"Stop\",\"project\":\"myapp\"}")
			fmt.Println()
			fmt.Println("Controlled Sessions:")
			fmt.Println("  An external agent (the \"pilot\") reads pane state off the socket and")
			fmt.Println("  pushes the next instruction back in. Run with -c to watch the traffic.")
			fmt.Println()
			fmt.Println("  {\"type\":\"pilot\",\"event\":\"start\",\"pane\":0,\"goal\":\"...\",\"steps\":3}")
			fmt.Println("  {\"type\":\"send\",\"pane\":0,\"text\":\"run the tests\",\"label\":\"step 1/3\"}")
			fmt.Println("  {\"type\":\"send\",\"pane\":0,\"keys\":[\"escape\"],\"enter\":false}")
			fmt.Println("  {\"type\":\"send\",\"pane\":0,\"text\":\"line one\\nline two\",\"typed\":true}")
			fmt.Println("  {\"type\":\"send\",\"pane\":0,\"text\":\"/tmp/shot.png\",\"paste\":true,\"enter\":false}")
			fmt.Println("  {\"type\":\"pilot\",\"event\":\"finish\",\"summary\":\"all green\"}")
			fmt.Println()
			fmt.Println("  `send` writes to a pane even when it is idle — steering a finished")
			fmt.Println("  turn is the point — and clears its done state like a real keystroke.")
			fmt.Println("  \"typed\":true types the text as keystrokes (newlines as ctrl-j), so a")
			fmt.Println("  TUI never mistakes it for a paste; \"paste\":true sends it as one")
			fmt.Println("  bracketed paste, even a single line or an empty one.")
			fmt.Println()
			fmt.Println("  Claude Code panes (`claude ...` panes, and panes declared with")
			fmt.Println("  --controller claude-code) are GATED: `send` waits until the input box")
			fmt.Println("  can take text, presses Enter only once the box holds exactly what was")
			fmt.Println("  typed, and answers ok only when the prompt shows up as taken. Otherwise")
			fmt.Println("  it answers busy or not_accepted with a reason. Enter may only be the")
			fmt.Println("  last key, and a dialog never gets one: \"dismissDialogs\":true presses")
			fmt.Println("  Escape (it never approves), \"noGate\":true sends as for any other pane.")
			fmt.Println("  Claude panes run in normal editor mode: magmux adds or merges")
			fmt.Println("  --settings='{\"editorMode\":\"normal\"}', because vim mode reads typed")
			fmt.Println("  text as commands. A wrapper must do that itself (editorOverride")
			fmt.Println("  \"delegated\"); if -- INSERT -- shows, sends are refused busy/vim_mode.")
			fmt.Println("  A typed send writes each chunk only once the box shows exactly what")
			fmt.Println("  was written before it. \"expectBox\":\"[Image #1]\" types into a box that")
			fmt.Println("  already holds exactly that (anything else is busy/box_not_empty, with")
			fmt.Println("  nothing written); every check then expects it plus the text.")
			fmt.Println("  {\"type\":\"send\",\"pane\":0,\"text\":\"describe it\",\"typed\":true,\"expectBox\":\"[Image #1]\",\"enter\":false}")
			fmt.Println("  capabilities: typed-verify expect-box")
			fmt.Println()
			fmt.Println("Pane lifecycle (a message with an \"id\" gets one `reply` back):")
			fmt.Println("  {\"type\":\"open_pane\",\"id\":1,\"cmd\":\"claude\",\"cwd\":\"/proj\",\"split\":\"vertical\"}")
			fmt.Println("  {\"type\":\"close_pane\",\"id\":2,\"pane\":1,\"force\":false}")
			fmt.Println("  {\"type\":\"focus\",\"id\":3,\"pane\":0}")
			fmt.Println()
			fmt.Println("  Panes created from -e get ids 0..N-1 in ARGUMENT ORDER; magmux's own")
			fmt.Println("  panes (the control panel) are appended after them, whether or not -c")
			fmt.Println("  was passed. So the first pane an agent opens is not necessarily 1.")
			fmt.Println()
			fmt.Println("  Pane indices are permanent: closing a pane leaves a tombstone rather")
			fmt.Println("  than renumbering, so ids go sparse and never move under a caller.")
			fmt.Println()
			fmt.Println("  Events: SessionStart, UserPromptSubmit, PreToolUse, PostToolUse,")
			fmt.Println("          Stop, Notification, PermissionRequest, PreCompact, PostCompact,")
			fmt.Println("          SessionEnd")
			fmt.Println()
			fmt.Println("  Claude Code hook example (.claude/settings.json):")
			fmt.Println("    {\"hooks\":{\"Stop\":[{\"matcher\":\".*\",\"hooks\":[{")
			fmt.Println("      \"type\":\"command\",")
			fmt.Println("      \"command\":\"echo '{\\\"type\\\":\\\"agent\\\",\\\"pane\\\":0,\\\"event\\\":\\\"Stop\\\"}' | socat - UNIX:$MAGMUX_SOCK\"")
			fmt.Println("    }]}]}}")
			fmt.Println()
			fmt.Println("Environment:")
			fmt.Println("  MAGMUX_THEME    light | dark | auto. Second in the order: --theme beats it,")
			fmt.Println("                  and it beats TERM_THEME, the OSC 11 probe and COLORFGBG.")
			fmt.Println("                  Set it when a terminal answers OSC 11 wrongly.")
			fmt.Println("  TERM_THEME      light | dark, as set by the terminal or shell. Third in the")
			fmt.Println("                  order; when it answers, magmux does not probe the terminal")
			fmt.Println("                  at all. Any other value (including auto) is ignored without")
			fmt.Println("                  a warning: the variable is not magmux's to police.")
			fmt.Println("  COLORFGBG       fg;bg or fg;x;bg colour indexes (rxvt, konsole, iTerm2).")
			fmt.Println("                  Consulted only when the probe was skipped or did not answer.")
			fmt.Println("                  Background 0-6 or 8 is dark, 7 or 9-15 is light.")
			fmt.Println("  MAGMUX_SCROLLBACK  Lines of history kept per pane (default: 1000, 0 off).")
			fmt.Println("                  Only the primary screen records; the ring fills lazily,")
			fmt.Println("                  so a pane that never scrolls costs nothing.")
			fmt.Println("  MAGMUX_AGENTS   1 to observe Claude Code's session registry while magmux")
			fmt.Println("                  runs, matching each session to the pane it is in. Off by")
			fmt.Println("                  default, and READ-ONLY when on. `magmux agents` is the same")
			fmt.Println("                  layer as a standalone command.")
			fmt.Println("  MAGMUX_SOCK_DIR Directory for the IPC socket (default: /tmp). --sock-dir")
			fmt.Println("                  wins over it, and then it is not checked. Fatal if it is")
			fmt.Println("                  unusable, like the flag. Set this in an MCP client's own")
			fmt.Println("                  env block as well: --sock-dir cannot reach a `magmux mcp`")
			fmt.Println("                  that the client started in its own process tree.")
			fmt.Println("  MAGMUX_SEL_FG   Selection foreground (256-color index, default: 0)")
			fmt.Println("  MAGMUX_SEL_BG   Selection background (256-color index, default: 220)")
			fmt.Println("  MAGMUX_TOKEN    The --listen bearer token. Wins over --token-file and is")
			fmt.Println("                  NEVER written to disk. There is no --token flag on purpose:")
			fmt.Println("                  a value on a command line is in every ps listing. It is also")
			fmt.Println("                  what a plugin you start YOURSELF registers with, with or")
			fmt.Println("                  without --listen; plugins magmux starts get their own.")
			fmt.Println("  MAGMUX_VIEW_TOKEN  The read-only token, same order and same rule.")
			fmt.Println("  MAGMUX_FIREBASE The --firebase config path, for when a flag cannot be")
			fmt.Println("                  passed. The flag wins. Like the tokens, it is dropped from")
			fmt.Println("                  every pane's environment: it names a service-account key.")
			fmt.Println("  MAGMUX_DEBUG    Enable debug logging to /tmp/magmux-debug.log")
			os.Exit(0)
		}
	}

	shell := getUserShell()

	// Parse flags (args is Main's parameter: os.Args[1:], passed by the shim)
	var gridFile string
	var customCmds []PaneConfig
	autoExit := false
	withControl := false
	noStatus := false
	noIdleDone := false
	headless := false
	var autoClose time.Duration
	var sockID string
	viewSock := false
	var sockDirArg string
	var themePref string
	var remoteOpts remoteOptions
	var pluginCmds []string
	var firebaseArg string
	var controllerArg string
	controllerSet := false
	var sessionIDArg, transcriptArg string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--controller":
			// Recorded only, and position-independent like -w: claudish puts
			// it before -e, and it applies to every -e/-g pane whichever side
			// of them it sits. Validated after the loop, so a repeated flag is
			// judged on the value that wins. A trailing flag with no value is
			// recorded as "" and refused as an unknown controller, rather than
			// silently doing nothing like a valueless -e does.
			controllerSet = true
			controllerArg = ""
			if i+1 < len(args) {
				i++
				controllerArg = args[i]
			}
		case "--session-id", "--transcript":
			// Recorded only, position-independent like --controller, and
			// checked after the loop with it (applyBindingFlags).
			v := ""
			if i+1 < len(args) {
				v = args[i+1]
			}
			if v == "" {
				fmt.Fprintf(os.Stderr, "magmux: %s needs a value\n", args[i])
				os.Exit(1)
			}
			if args[i] == "--session-id" {
				sessionIDArg = v
			} else {
				transcriptArg = v
			}
			i++
		case "--firebase":
			if i+1 < len(args) {
				i++
				// Recorded only. It is LOADED below, with the rest of the
				// pre-init() validation, so a bad config is one message in one
				// place beside the token and TLS failures.
				firebaseArg = args[i]
			}
		case "--listen":
			if i+1 < len(args) {
				i++
				remoteOpts.listen = args[i]
			}
		case "--token-file":
			if i+1 < len(args) {
				i++
				remoteOpts.tokenFile = args[i]
			}
		case "--view-token-file":
			if i+1 < len(args) {
				i++
				remoteOpts.viewTokenFile = args[i]
			}
		case "--view-op":
			if i+1 < len(args) {
				i++
				// Ignored with a message rather than fatal, and that direction
				// is chosen deliberately: this flag GRANTS, so ignoring it can
				// only ever narrow what a viewer may do. A malformed value that
				// exited 1 would be the safer-looking choice and the more
				// dangerous one, because it invites a typo to be "fixed" by
				// broadening the value. A name with no dot cannot be a plugin
				// op, and no built-in has one, so the dot is the whole guard
				// against this flag handing a viewer a shell.
				if auth.ValidViewOp(args[i]) {
					remoteOpts.viewOps = append(remoteOpts.viewOps, args[i])
				} else {
					fmt.Fprintf(os.Stderr,
						"magmux: ignoring --view-op %q (want a fully qualified plugin.op)\n", args[i])
				}
			}
		case "--tls-cert":
			if i+1 < len(args) {
				i++
				remoteOpts.tlsCert = args[i]
			}
		case "--tls-key":
			if i+1 < len(args) {
				i++
				remoteOpts.tlsKey = args[i]
			}
		case "--allow-origin":
			if i+1 < len(args) {
				i++
				remoteOpts.allowOrigins = append(remoteOpts.allowOrigins, args[i])
			}
		case "--plugin":
			if i+1 < len(args) {
				i++
				// Taken verbatim: it is a shell command line, and the shell is
				// what decides what its quoting means. Nothing is validated
				// here because there is nothing magmux can usefully check — a
				// command that does not exist fails at spawn, with the shell's
				// own message, in the plugin's own log.
				pluginCmds = append(pluginCmds, args[i])
			}
		case "-g":
			if i+1 < len(args) {
				i++
				gridFile = args[i]
			}
		case "-e":
			if i+1 < len(args) {
				i++
				customCmds = append(customCmds, PaneConfig{
					Cmd:  shell,
					Args: []string{"-l", "-c", args[i]},
				})
			}
		case "--label":
			if i+1 < len(args) {
				i++
				// Binds to the PRECEDING -e by mutating the last element of the
				// list -e appends to, so "preceding" needs no extra state.
				//
				// Deliberate behaviours: two --label after one -e, last wins
				// silently (as a repeated --id does); a value that looks like a
				// flag is consumed as the label, identically to -g/-e/-x/--id/
				// --theme; and --label before any -e is warned and DROPPED, not
				// deferred — a flag that attaches forwards and backwards has no
				// readable rule.
				if len(customCmds) == 0 {
					// Warned, not fatal: the file's convention for --id and
					// --theme. A dropped label costs the caller a name and
					// nothing else, but silence would leave them wondering why
					// `list` never shows it.
					fmt.Fprintf(os.Stderr, "magmux: ignoring --label %q (no preceding -e)\n", args[i])
					break
				}
				customCmds[len(customCmds)-1].Label = args[i]
			}
		case "-w":
			autoExit = true
		case "-c", "--control":
			// Now means "start with the panel VISIBLE". Every session gets a
			// panel either way; without this it starts hidden and the sessions
			// have the whole terminal. Kept on the same flag deliberately, so
			// `magmux -c …` looks exactly as it always has.
			withControl = true
		case "--no-status":
			noStatus = true
		case "--no-idle-done":
			noIdleDone = true
		case "--headless":
			// Only ever sets it. The flag FORCES the mode; init() can still
			// turn it on by itself when stdin is not a terminal, and that
			// auto-degrade lives there rather than here so a test can reach the
			// mode without spawning a process.
			headless = true
		case "-x", "--close-after":
			if i+1 < len(args) {
				i++
				var secs int
				if _, err := fmt.Sscanf(args[i], "%d", &secs); err == nil && secs > 0 {
					autoClose = time.Duration(secs) * time.Second
				}
			}
		case "--theme":
			if i+1 < len(args) {
				i++
				if theme.ValidSetting(args[i]) {
					themePref = args[i]
				} else {
					// Ignored rather than fatal, like --id: auto-detection
					// still runs, so a typo costs the chosen palette and
					// nothing else. Said out loud, because "my --theme did
					// nothing" is otherwise silent.
					fmt.Fprintf(os.Stderr, "magmux: ignoring --theme %q (want light, dark or auto)\n", args[i])
				}
			}
		case "--id":
			if i+1 < len(args) {
				i++
				if sockdir.ValidSocketID(args[i]) {
					sockID = args[i]
				} else {
					// Ignored rather than fatal: the pid socket still binds, so
					// a bad name costs the caller its chosen path and nothing
					// else. Said out loud, because an agent polling
					// /tmp/magmux-<name>.sock would otherwise just hang.
					fmt.Fprintf(os.Stderr, "magmux: ignoring --id %q (allowed: A-Z a-z 0-9 _ -, max 64, not all digits)\n", args[i])
				}
			}
		case "--view-sock":
			viewSock = true
		case "--sock-dir":
			if i+1 < len(args) {
				i++
				// Only recorded here. It is RESOLVED after the loop, once
				// sockID is settled — see below.
				sockDirArg = args[i]
			}
		}
	}

	// The socket directory: --sock-dir, else MAGMUX_SOCK_DIR, else /tmp, through
	// the one resolver `magmux mcp` uses too. An unusable directory is FATAL,
	// unlike a bad --id: an agent polling the directory it asked for must get
	// an exit status and a reason, not a socket somewhere else. This runs
	// before prepareRemote and init(), so stderr is still a plain terminal and
	// there is nothing to restore.
	muxSockDir, err := sockdir.Resolve(sockDirArg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
		return 1
	}
	// Three carriers, because there are three audiences. The package var
	// reaches the MCP call sites in this process that have no *Magmux to ask;
	// the field is what this magmux binds; the env var reaches CHILDREN,
	// including a `magmux mcp` started from inside a pane. It cannot reach an
	// MCP server the client started in its own process tree — nothing magmux
	// does at runtime can — which is why MAGMUX_SOCK_DIR exists as an env var at
	// all and not as a flag-only feature. Without the flag the env var, if any,
	// is already what children inherit.
	sockdir.Dir = muxSockDir
	if sockDirArg != "" {
		os.Setenv("MAGMUX_SOCK_DIR", muxSockDir)
	}

	// Determine commands and mode
	useGrid := false
	var commands []PaneConfig

	if gridFile != "" {
		// -g overrides -e, and so it also discards anything --label attached to
		// an -e. Said out loud once, because a label that silently vanishes is
		// indistinguishable from a label magmux does not support.
		for _, c := range customCmds {
			if c.Label != "" {
				fmt.Fprintf(os.Stderr, "magmux: -g overrides -e, so --label names are ignored\n")
				break
			}
		}
		absPath, err := filepath.Abs(gridFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
			os.Exit(1)
		}
		cmds, err := parseGridFile(absPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
			os.Exit(1)
		}
		if len(cmds) == 0 {
			fmt.Fprintf(os.Stderr, "magmux: grid file has no commands\n")
			os.Exit(1)
		}
		commands = cmds
		useGrid = true
	} else if len(customCmds) > 0 {
		commands = customCmds
		useGrid = true
	} else if withControl {
		// -c with no commands is a bare control panel: useful for watching a
		// pilot drive nothing yet, and it keeps the flag from silently
		// falling through to the default 3-shell layout.
		commands = nil
		useGrid = true
	} else {
		// Default: 3 panes running user's login shell
		commands = []PaneConfig{
			{Cmd: shell, Args: []string{"-l"}},
			{Cmd: shell, Args: []string{"-l"}},
			{Cmd: shell, Args: []string{"-l"}},
		}
	}

	// --controller, decided here: after the commands exist and before
	// anything has been written, bound or spawned, so a refusal is a plain
	// line on a normal terminal and an exit with nothing to clean up.
	if controllerSet {
		if err := applyControllerFlag(commands, controllerArg, gridFile != "" || len(customCmds) > 0); err != nil {
			fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
			os.Exit(1)
		}
	}
	if err := applyBindingFlags(commands, sessionIDArg, transcriptArg, controllerSet, gridFile == "" && len(customCmds) == 1); err != nil {
		fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
		os.Exit(1)
	}

	// The control panel is the last pane, so session panes keep the indices a
	// pilot would naturally use (pane 0 is the first -e command).
	//
	// Only when it starts VISIBLE. A panel that starts hidden is installed
	// after the layout is built (installHiddenPanel) rather than handed to the
	// builders, so the visible layout is byte-identical to a magmux with no
	// panel at all — see that function for why the builders cannot take it.
	if withControl && useGrid {
		commands = append(commands, PaneConfig{Control: true})
	}

	// The ONE read of MAGMUX_AGENTS. It decides two things that must never
	// disagree — whether observation starts, and whether the control panel is
	// on-box only (ADR-X5) — so it is read once, here, before init(), the
	// socket, the hub and the Firebase mirror exist, and both take this value.
	observeAgents := obsEnabled(os.Getenv(obsEnvVar))

	mux := &Magmux{
		gridMode:       useGrid,
		panelPrivate:   observeAgents,
		autoExit:       autoExit,
		hideStatus:     noStatus,
		noIdleDone:     noIdleDone,
		headless:       headless,
		autoCloseAfter: autoClose,
		sockID:         sockID,
		viewSock:       viewSock,
		viewGrants:     auth.NewStore("", "", remoteOpts.viewOps),
		sockDir:        muxSockDir,
		themePref:      themePref,
		sockDone:       make(chan struct{}),
		layoutReady:    make(chan struct{}),
		control:        newControlPanel(),
		controllerFactories: []ControllerFactory{
			claudeCodeFactory,
		},
	}

	// A plugin an operator runs BY HAND authenticates with the session token,
	// and that is worth something even with no --listen: a developer debugging
	// a plugin runs `MAGMUX_TOKEN=... magmux -e sh` and then starts the plugin
	// in another terminal, without opening a port to do it. A magmux with
	// neither --listen nor MAGMUX_TOKEN has no session token at all, and then
	// only plugins it spawned itself can register — which is the right answer,
	// because it never issued a credential anybody else could hold.
	mux.remoteToken = os.Getenv("MAGMUX_TOKEN")

	// Remote control, BEFORE init(), and every part of it: the tokens are
	// resolved and a generated one is written to its final name, the TLS pair
	// is loaded, the insecure-bind warning is printed, and the listener binds.
	//
	// Before init() because all four failures have to be a plain line on stderr
	// and an exit 1 while magmux still owns a normal terminal — after init()
	// there is an alternate screen in the way and raw mode on top of it, and a
	// message printed there is either invisible or corrupts the frame. And
	// because the token file is renamed into place before the port accepts, an
	// accepting port implies a readable token: that is the readiness signal.
	var rem *remote
	if remoteOpts.enabled() {
		r, err := mux.prepareRemote(remoteOpts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
			os.Exit(1)
		}
		rem = r
		// The session token reaches exactly one other thing: the plugin host,
		// so a plugin an operator started by hand can register with the
		// credential they already have in MAGMUX_TOKEN. Plugins magmux spawns
		// get their own one-time token and never see this one.
		mux.remoteToken = r.tokens.Token
		// stderr, never stdout: --headless writes zero bytes to stdout and that
		// rule has no exceptions. The token itself is never printed.
		rem.note(os.Stderr)
		defer rem.cleanup()
	}

	// The Firebase mirror, also BEFORE init(), and for the same reasons: the
	// config is parsed, databaseURL is put through the host predicate, the
	// service-account key is parsed and the HMAC key is read off disk, and every
	// one of those failures has to be a plain line on a normal terminal.
	//
	// Nothing here touches the network. The adapter's Start runs after the
	// layout exists, beside markLayoutReady.
	var fb *firebase.Adapter
	if path := firebaseConfigPath(firebaseArg); path != "" {
		a, err := mux.prepareFirebase(path)
		if err != nil {
			rem.cleanup()
			fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
			os.Exit(1)
		}
		fb = a
		firebaseNote(fb)
		defer mux.cleanupFirebase()
	}

	if err := mux.init(); err != nil {
		// Explicit, because os.Exit runs no defer: the generated token names a
		// credential for a port nothing will ever serve, and it must not
		// outlive the attempt.
		rem.cleanup()
		fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
		os.Exit(1)
	}
	defer mux.restore()

	// Subscribe to SIGWINCH now, before the socket is served: from the moment
	// a client can read the boot size, a window change must not be lost, and a
	// SIGWINCH sent before signal.Notify is ignored by default and gone. Only
	// the subscription is early. The goroutine that reads it and touches the
	// layout starts after markLayoutReady (handleSIGWINCH below), and then
	// handles a signal buffered in the gap by reading the current size.
	winch := mux.subscribeSIGWINCH()

	// Publish MAGMUX_SOCK before any child forks, so every child inherits it.
	// The path is derived from the pid or --id, so it is known before the
	// listener exists.
	mux.sockPath = mux.socketPath()
	os.Setenv("MAGMUX_SOCK", mux.sockPath)

	// Bind SYNCHRONOUSLY, before any pane or plugin is forked. A magmux that
	// cannot bind must not run: a caller polling the path it was promised
	// would wait on a socket that never appears, and every child would be
	// told a MAGMUX_SOCK nothing answers. Unwound like the layout failures
	// below, so the message lands on the restored terminal.
	ln, err := mux.listenSocket()
	if err != nil {
		mux.restore()
		rem.cleanup()
		fmt.Fprintf(os.Stderr, "magmux: socket %s: %v\n", mux.sockPath, err)
		os.Exit(1)
	}
	// The view socket binds right after it, under the same rule: before any
	// child forks, and fatal when it cannot bind, because a viewer told to
	// watch this path would otherwise wait forever. The control socket was
	// already bound, so a failure here removes it too.
	if mux.viewSock {
		mux.viewSockPath = mux.viewSocketPath()
		vln, err := mux.listenViewSocket()
		if err != nil {
			ln.Close()
			os.Remove(mux.sockPath)
			mux.restore()
			rem.cleanup()
			fmt.Fprintf(os.Stderr, "magmux: view socket %s: %v\n", mux.viewSockPath, err)
			os.Exit(1)
		}
		mux.viewLn = vln
		go mux.serveViewSocket(vln)
	}
	// The accept loop and its teardown run on their own goroutine; the
	// listener is already bound, so a client connecting from here on is
	// queued and then held at the door until markLayoutReady.
	go mux.serveSocket(ln)
	// The HTTP surface comes up with it. Its listener is already bound, so a
	// client connecting now is ACCEPTED and answered rather than refused at the
	// TCP level; until markLayoutReady it gets 503 not_ready on the streaming
	// endpoints, which is the same answer the socket gives in the same window.
	rem.serve()
	// A connection is accepted from this moment on, but the layout does not
	// exist yet, so nothing is served until markLayoutReady below. The defer is
	// the safety net: an early os.Exit takes the waiters with the process, but
	// any other way out of main must release them or a client sits on the
	// timeout for no reason.
	defer mux.markLayoutReady()

	// Plugins start HERE: after MAGMUX_SOCK is published and before the layout
	// exists. A plugin's first act is to dial that socket, and a connection
	// that arrives before the layout is simply held at the door
	// (waitLayoutReady) rather than served an empty pane table — so starting
	// them now buys a runtime's worth of startup in parallel with the panes,
	// and costs nothing in ordering.
	mux.startPlugins(pluginCmds)

	// The private settings directory's two sweeps (claude_settings.go). The
	// dead-owner sweep runs synchronously before any pane is built, beside
	// listenSocket's ReapStale and under the same deadline; the exit sweep
	// takes whatever copy this process still owns. It is a defer of its own,
	// not part of restore(), because restore() returns early headless — which
	// is exactly the mode the driven panes that get a copy run in. A hard exit
	// (second signal, SIGKILL) skips it, and the next start's sweep reaps it.
	mux.sweepSettings()
	defer mux.removeOwnSettings()

	build := mux.buildLayout
	if useGrid {
		build = mux.buildGrid
	}
	if err := build(commands); err != nil {
		mux.restore()
		// os.Exit runs no defer, so the listener, the generated token and any
		// settings copy an earlier pane of this layout was given go here by
		// hand, exactly as they do on the init() path.
		rem.cleanup()
		mux.removeOwnSettings()
		fmt.Fprintf(os.Stderr, "magmux: %v\n", err)
		os.Exit(1)
	}

	// Every session gets a panel, whether or not -c was passed; without -c it
	// starts hidden and Ctrl-G p reveals it. This runs after the layout so the
	// panel takes the last id and the session layout is untouched.
	if !withControl {
		mux.installHiddenPanel()
	}

	// Bind the panel to whichever pane was built for it, and keep focus on a
	// real session — typing into the panel does nothing, so starting there
	// would look broken.
	//
	// Under treeMu because the socket server is already accepting connections:
	// a client that connects right now runs buildPaneResults, which reads
	// m.focused. The panel's own pane pointer is cp.mu's (attach takes it), and
	// the order treeMu -> cp.mu is the documented one.
	mux.treeMu.Lock()
	live := mux.livePanesLocked(nil)
	for _, p := range live {
		if p.isControl {
			mux.control.attach(p)
			// The pane Ctrl-G p toggles. Already set on the hidden path; this
			// is the -c one, where the builders made it as an ordinary pane.
			mux.panel = p
			if mux.focused == p {
				for _, q := range live {
					if !q.isControl {
						mux.focused = q
						break
					}
				}
			}
		}
	}
	mux.treeMu.Unlock()
	mux.control.markDirty()

	mux.startReadLoops()
	mux.attachControllers()

	// The layout is now real AND live: panes exist, their read loops are
	// running and their controllers are attached. Only now is the connect-time
	// aggregate worth anything — published here rather than straight after
	// buildGrid so a client's first snapshot describes panes that can actually
	// change state, not a layout still being wired up.
	mux.markLayoutReady()

	// The session-observation pipeline. HERE and not in init(): pane ids are
	// final only now — the panel takes the last one — and init() returns early
	// when headless, which is the mode this most needs to work in. Opt-in; see
	// startObservationIfEnabled.
	//
	// The signal oracle is passed IN, and this is one of only two places in
	// the program that builds it — the other is `magmux agents` (obscmd.go). It
	// is claudestate's proclive: kill(pid, 0), ESRCH is gone, EPERM and nil
	// are alive, anything else undetermined. It is a parameter rather than a
	// default so that no test can reach kill(pid, 0) without naming
	// proclive.New itself, which nothing under _test.go is allowed to do; see
	// TestNoTestCanReachTheSignalOracle.
	mux.startObservationIfEnabled(observeAgents, proclive.New())

	// The mirror subscribes HERE, on the same reasoning and one line later: its
	// first write is the connect-time aggregate, and a mirror seeded from a
	// half-built layout would show panes with no state until something moved.
	mux.startFirebase(fb)

	// Start a waiter for every child, grid mode or not: waitForChild is the
	// only caller of cmd.Wait, so gating it on grid mode left the default
	// three-shell layout leaking a zombie per exited shell. The grid-only part
	// (the ✓ DONE / ✗ FAIL tombstone and the `exit` event) is gated inside
	// waitForChild by p.gridMode, so nothing about non-grid rendering changes.
	for _, p := range live {
		if p.isControl {
			continue // no child to wait on
		}
		go mux.waitForChild(p)
	}

	// Registered HERE, after markLayoutReady, and not one line earlier — see
	// handleSignals for the startup data race that placement exists to avoid.
	// The SIGWINCH handler starts here for the same reason; its subscription
	// was made before the socket opened (subscribeSIGWINCH), so a resize in
	// between is waiting in winch and is handled now.
	mux.handleSignals()
	mux.handleSIGWINCH(winch)

	go mux.renderLoop()
	if mux.headless {
		// inputLoop cannot be the thing that blocks here. Its stdin goroutine
		// closes stdinCh on the first Read error, and stdin of /dev/null is EOF
		// on the first read — so inputLoop would return in microseconds, main
		// would fall through to waitSocketShutdown, and a -w run would exit
		// before a single pane had produced output. There is also nothing to
		// route: no keystrokes, no mouse, no chords.
		//
		// m.quit is closed by exactly two things that can reach a headless run:
		// render()'s quitOnce for -w / -x, and the signal loop. See --help for
		// the two shapes where -w never fires.
		<-mux.quit
	} else {
		mux.inputLoop()
	}

	// The quit path, and not restore(): restore() returns early when headless,
	// so stopping there would leak the pipeline's goroutines in exactly the
	// mode it is most useful in. Stop is the shutdown barrier — it returns
	// only once the watcher, every actor and the hub have finished.
	mux.stopObservation()

	// The socket server broadcasts the final `results` event and then closes
	// each subscriber, giving it a clean EOF *after* that event. That happens
	// in a goroutine woken by m.quit, so we must let it finish — exiting here
	// races it and drops results entirely.
	mux.waitSocketShutdown(3 * time.Second)

	// Plugins go after that, and the order is their graceful exit: the hub has
	// already given every subscriber — plugins included — results, then
	// shutdown, then EOF, so a well-behaved plugin has already left of its own
	// accord. What follows is SIGTERM to each process group, a second, SIGKILL,
	// and cmd.Wait, so nothing is orphaned and nothing is left a zombie.
	mux.stopPlugins()

	// The HTTP subscribers were finalized by the same Hub.Finalize the socket's
	// were — results, shutdown, EOF, on whatever transport each was on — so
	// what is left here is a listener to drop and a credential to stop
	// existing.
	rem.cleanup()

	// The mirror had its final flush inside shutdownSocket, beside the finals
	// every other subscriber got. What is left is to stop its goroutines.
	mux.cleanupFirebase()

	// Cleanup socket (normally already removed by the teardown above)
	if mux.sockPath != "" {
		os.Remove(mux.sockPath)
	}
	if mux.viewSockPath != "" {
		os.Remove(mux.viewSockPath)
	}

	mux.cleanup()
	return 0
}

// applyControllerFlag carries a --controller value onto every -e/-g pane's
// PaneConfig.Controller, which every builder copies through newPaneFor. It is
// called only when the flag was given. The control panel is never declared:
// it has no process, let alone a Claude one.
//
// Two refusals, both fatal: a value that is not a known controller, and a
// flag with no -e/-g pane to apply to (`magmux --controller claude-code`, or
// with only -c) — a flag that silently does nothing is the failure this repo
// keeps refusing.
func applyControllerFlag(commands []PaneConfig, name string, haveSessions bool) error {
	if name != claudeCodeName {
		return fmt.Errorf("unknown controller %q (known: %s)", name, knownControllers)
	}
	if !haveSessions {
		return fmt.Errorf("--controller applies to -e/-g panes and there are none")
	}
	for i := range commands {
		if !commands[i].Control {
			commands[i].Controller = name
		}
	}
	return nil
}

// Suppress unused import warning
var _ = io.EOF
var _ = math.MaxInt

// applyBindingFlags carries --session-id / --transcript onto the one -e pane
// (claude_binding.go). A session id names ONE session, so it needs exactly one
// -e pane and no -g — binding several panes to one transcript would put one
// session's state on all of them — and it needs --controller claude-code,
// because only the Claude controller reads a transcript. Every refusal is
// fatal, before anything is spawned: a binding that silently does nothing
// leaves the caller trusting a gate that reads somebody else's session.
func applyBindingFlags(commands []PaneConfig, id, path string, controllerSet, oneSession bool) error {
	id, path, err := normalizeBinding(id, path)
	if err != nil || id == "" {
		return err
	}
	if !controllerSet {
		return fmt.Errorf("--session-id and --transcript need --controller claude-code")
	}
	if !oneSession {
		return fmt.Errorf("--session-id and --transcript bind one session, so they need exactly one -e pane and no -g")
	}
	for i := range commands {
		if !commands[i].Control {
			commands[i].SessionID, commands[i].Transcript = id, path
		}
	}
	return nil
}
