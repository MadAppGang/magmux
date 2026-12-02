package mux

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/pty"
)

// TestASIGWINCHBeforeTheHandlerStartsIsNotLost raises a SIGWINCH after the
// subscription and before the handler goroutine exists, which is the startup
// window between the socket opening and handleSIGWINCH. The signal must wait
// in the channel and be handled once the handler starts, reading the size the
// terminal has NOW.
//
// REGRESSION: a SIGWINCH between the socket opening and the handler starting was lost.
func TestASIGWINCHBeforeTheHandlerStartsIsNotLost(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	m := newTestMux(t, ctrlPanes(1)...)
	m.stdin = slave
	defer m.quitOnce.Do(func() { close(m.quit) })

	winch := m.subscribeSIGWINCH()
	if winch == nil {
		t.Fatal("an interactive magmux did not subscribe to SIGWINCH")
	}
	defer signal.Stop(winch)

	// The window changes before the handler exists. The signal is placed in
	// the subscribed channel exactly as signal.Notify would buffer it: no
	// test may send a real signal (TestNoTestCanReachTheSignalOracle), and the
	// slave is not this process's controlling tty anyway. The real signal on
	// a real terminal is TestResizeSurvivesSIGWINCH's; the subscription's
	// placement in Main is TestMainSubscribesToSIGWINCHBeforeTheSocketOpens'.
	pty.SetWinSize(master, 31, 97)
	select {
	case winch <- syscall.SIGWINCH:
	default:
		t.Fatal("the SIGWINCH channel has no room for one pending signal")
	}

	// Only now does the handler start, and it must find the pending signal.
	m.handleSIGWINCH(winch)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, c := screenSize(m); r == 31 && c == 97 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, c := screenSize(m)
	t.Fatalf("a SIGWINCH raised before the handler started was lost: screen is %dx%d, want 31x97", r, c)
}

// TestHeadlessSubscribesToNoSIGWINCH: headless geometry is synthetic, so
// headless neither subscribes nor starts a handler.
func TestHeadlessSubscribesToNoSIGWINCH(t *testing.T) {
	m := &Magmux{headless: true, quit: make(chan struct{})}
	if ch := m.subscribeSIGWINCH(); ch != nil {
		signal.Stop(ch)
		t.Fatal("a headless magmux subscribed to SIGWINCH")
	}
	m.handleSIGWINCH(nil) // must start nothing and not panic
}

// TestMainSubscribesToSIGWINCHBeforeTheSocketOpens holds the placement in
// Main: the subscription must come before the socket is served and before
// the layout is marked ready, because a client may read the boot size from
// then on and a SIGWINCH sent before signal.Notify is ignored by default.
// The handler itself still starts after markLayoutReady.
//
// REGRESSION: a SIGWINCH between the socket opening and the handler starting was lost.
func TestMainSubscribesToSIGWINCHBeforeTheSocketOpens(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "cli.go", nil, 0)
	if err != nil {
		t.Fatalf("parse cli.go: %v", err)
	}
	var main *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "Main" {
			main = fd
		}
	}
	if main == nil {
		t.Fatal("no func Main in cli.go")
	}
	first := map[string]token.Pos{}
	last := map[string]token.Pos{}
	ast.Inspect(main.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		if _, seen := first[name]; !seen {
			first[name] = call.Pos()
		}
		last[name] = call.Pos()
		return true
	})
	for _, name := range []string{"subscribeSIGWINCH", "serveSocket", "markLayoutReady", "handleSIGWINCH"} {
		if _, ok := first[name]; !ok {
			t.Fatalf("Main never calls %s", name)
		}
	}
	at := func(p token.Pos) string { return fset.Position(p).String() }
	sub := first["subscribeSIGWINCH"]
	if sub > first["serveSocket"] {
		t.Errorf("subscribeSIGWINCH (%s) runs after serveSocket (%s): a resize in between is lost",
			at(sub), at(first["serveSocket"]))
	}
	if sub > first["markLayoutReady"] {
		t.Errorf("subscribeSIGWINCH (%s) runs after markLayoutReady (%s): a resize in between is lost",
			at(sub), at(first["markLayoutReady"]))
	}
	if h := first["handleSIGWINCH"]; h < last["markLayoutReady"] {
		t.Errorf("handleSIGWINCH (%s) starts before the layout is ready (%s): it writes the tree the builders write unlocked",
			at(h), at(last["markLayoutReady"]))
	}
}
