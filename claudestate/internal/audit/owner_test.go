package audit

// One goroutine owns every descriptor of the darwin backend, watch/'s owner. It
// alone opens, registers and closes them. If one thread closes a descriptor
// while another registers it, close(2) can wait for ever, and then nothing can
// end the process. No test shows that reliably: the two must meet within
// microseconds. So this guard reads the source, in the files of watch/ that any
// darwin build compiles, tests excluded.
//
// It holds four rules:
//
//   - A call that opens, duplicates, closes or registers a descriptor stands
//     only in the functions ownerCalls names, where it runs on the goroutine
//     that runs the function: not in a go statement, not in a function literal
//     that is handed on, and never as a value.
//   - Only the owner's own methods can reach an owner. Its type is named nowhere
//     else but in newOwner, which returns a new one, and newOwner is called once,
//     in serve's "go newOwner(...).run()". So nothing else has a value to call a
//     method on. This is why the guard needs no types: a method name such as
//     close or add says nothing about what it is called on.
//   - A method of the owner starts no goroutine. It uses the owner only as the
//     x of an x.y, and only calls the owner's methods: one used as a value is a
//     finding, wherever the value goes. Nor does it hand on a function literal
//     that uses the owner.
//   - The files that only darwin builds start two goroutines: the owner, and the
//     helper of backend.look, which waits for the file system in the owner's
//     place. The helper gets paths and nothing else. Its code uses only the names
//     in helperNames, and of the backend only what helperFields lists: the
//     channel that takes the answer, the one that says the owner has ended, and
//     wake. The function that stats a path is copied to a local before the
//     goroutine starts. So it has no number, no kqueue, no owner
//     and none of the owner's maps.
//
// Out of its reach:
//
//   - What a number means. A registration in backend.wake, on the caller's
//     goroutine, with EV_ADD written as 1. A function that takes a number and
//     hands it to an allowed one.
//   - Order. It does not see that a close comes after the registration, or that
//     serve is called in a loop.
//   - A descriptor that os opens and closes inside one call, as os.ReadDir does.
//     Nobody else has its number, and nothing registers it.
//   - What the function behind backend.stat does with a path. It cannot open one
//     through a name that is guarded here.
//   - A slice of the owner's that a method first copies to a local and then hands
//     to backend.look. Only a path can be in it.
//   - Reflection, assembly and other packages. None of them is given a number. A
//     goroutine that another package starts, as time.AfterFunc does, is not
//     counted, but its code may not use a guarded name either.
//   - A file behind a build tag of its own, which only a build that sets the tag
//     compiles. A file behind a CPU level is read, whatever the level.

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ownerCalls: a guarded name -> the functions that may use it. An entry that
// matches nothing is a finding too. A name in capitals is syscall's or
// x/sys/unix's; the others are watch/'s own.
//
// newBackend makes the kqueue before the owner starts. backend.wake runs on a
// caller's goroutine and only triggers the one user event, which is there from
// the start.
var ownerCalls = map[string][]string{
	"Kqueue":   {"newBackend"},
	"Open":     {"owner.openWatched"},
	"Close":    {"newBackend", "owner.close", "owner.openWatched", "owner.teardown"},
	"EV_ADD":   {"newBackend", "owner.register"},
	"Kevent":   {"kevent"},
	"kevent":   {"newBackend", "backend.wake", "owner.register", "owner.run"},
	"register": {"owner.openWatched"},
	"serve":    {"newBackend"},
}

// calledOnce: a second registration of a descriptor, or a second owner of a
// kqueue, is what the backend exists to prevent.
var calledOnce = []string{"register", "serve"}

// helperNames are the names the helper goroutine may use beside its own locals,
// the paths it was given and the backend. helperFields are the backend's fields
// and methods it may use.
var (
	helperNames  = []string{"append", "command", "error", "false", "leadsNowhere", "make", "nil", "true"}
	helperFields = []string{"cmds", "done", "wake"}
)

// descriptorNames are the names in syscall and x/sys/unix that make, copy or
// close a descriptor, register one, or reach any system call by its number.
var descriptorNames = []string{
	"Open", "Openat", "Close", "Dup", "Dup2", "Dup3", "FcntlInt", "Kqueue", "Kevent", "EV_ADD",
	"Pipe", "Pipe2", "Socket", "Socketpair", "Accept",
	"Syscall", "Syscall6", "Syscall9", "RawSyscall", "RawSyscall6",
}

// osDescriptorNames give an *os.File or an *os.Root, which closes its
// descriptor on the caller's goroutine, or on the garbage collector's.
var osDescriptorNames = []string{"NewFile", "Open", "OpenFile", "OpenRoot", "OpenInRoot", "Create", "CreateTemp", "Pipe"}

// span is a piece of source whose code can run on another goroutine than the
// code around it.
type span struct{ from, to token.Pos }

func inSpan(spans []span, n ast.Node) bool {
	return slices.ContainsFunc(spans, func(s span) bool { return s.from <= n.Pos() && n.Pos() < s.to })
}

func ownerFindings(t *testing.T, all []file) []finding {
	t.Helper()
	var files []file
	methods := map[string]bool{} // the owner's
	for _, f := range nonTest(all) {
		if f.Dir != "watch" && !strings.HasPrefix(f.Dir, "watch/") || !buildsOn(t, f, "darwin") {
			continue
		}
		files = append(files, f)
		walkWithFuncs(f, func(fn string, _ ast.Node) {
			if m, ok := strings.CutPrefix(fn, "owner."); ok {
				methods[m] = true
			}
		})
	}

	var out []finding
	const rule = "one-owner"
	used := map[string]int{}
	starts, helpers := 0, 0
	for _, f := range files {
		// What a file for other systems too can name is not the darwin backend's.
		darwinOnly := !buildsOn(t, f, "linux")
		report := func(fn string, n ast.Node, detail string) {
			out = append(out, finding{File: f.Rel, Line: lineOf(f, n.Pos()), Func: fn, Rule: rule, Detail: detail})
		}
		sys, osNames := map[string]bool{}, importNames(f, "os")
		for _, p := range []string{"syscall", "golang.org/x/sys/unix"} {
			maps.Copy(sys, importNames(f, p))
		}
		if sys["."] || osNames["."] {
			report("", f.AST.Name, "a dot-import of os, syscall or unix cannot be audited")
		}
		for _, imp := range f.AST.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "C" || p == "unsafe" {
				report("", imp, "imports "+p+", which reaches system calls that cannot be audited")
			}
		}

		// What each node is part of, which the walk itself does not say.
		called := map[ast.Node]bool{} // the function of a call
		based := map[ast.Node]bool{}  // the x of an x.y
		named := map[ast.Node]bool{}  // a declared name, a receiver, or the y of an x.y
		start := map[ast.Node]bool{}  // the newOwner of the statement that starts the owner
		known := map[ast.Node]bool{}  // the go statements that start the owner and the helper
		var away []span
		walkWithFuncs(f, func(fn string, n ast.Node) {
			switch v := n.(type) {
			case *ast.CallExpr:
				called[v.Fun] = true
			case *ast.SelectorExpr:
				based[v.X], named[v.Sel] = true, true
			case *ast.TypeSpec:
				named[v.Name] = true
			case *ast.GoStmt:
				away = append(away, span{v.Pos(), v.End()})
			case *ast.FuncLit:
				if !called[v] { // the call around it was visited first
					away = append(away, span{v.Pos(), v.End()})
				}
			case *ast.FuncDecl:
				named[v.Name] = true
				if strings.HasPrefix(fn, "owner.") {
					ast.Inspect(v.Recv, func(n ast.Node) bool {
						if n != nil {
							named[n] = true
						}
						return true
					})
				}
				if fn == "serve" && v.Body != nil {
					for _, st := range v.Body.List { // not in a loop or a branch
						if id := ownerStart(st); id != nil {
							start[id], known[st] = true, true
							starts++
						}
					}
				}
				if fn == "backend.look" {
					g, problems := helperProblems(v)
					for _, p := range problems {
						report(fn, p.at, p.what)
					}
					if g != nil {
						known[g] = true
						helpers++
					}
				}
				if fn == "newOwner" && !returnsNew(v) {
					report(fn, v, "must be one statement that returns a new &owner{}, so that nobody else gets it")
				}
			}
		})

		var self string // the receiver, in a method of the owner
		walkWithFuncs(f, func(fn string, n ast.Node) {
			if name := guardedName(n, sys, osNames, named); name != "" {
				switch {
				case !slices.Contains(ownerCalls[name], fn):
					report(fn, n, name+" is for "+orNobody(ownerCalls[name])+" only")
				case inSpan(away, n):
					report(fn, n, name+" in a go statement or in a function literal that is handed on: it can run on another goroutine")
				case !called[n] && name != "EV_ADD":
					report(fn, n, name+" is used as a value, so it can be called anywhere")
				default:
					used[name+" in "+fn]++
				}
			}
			if id, ok := n.(*ast.Ident); ok && !named[id] {
				switch {
				case id.Name == "owner" && fn != "newOwner":
					report(fn, id, "names the owner's type: only its methods and newOwner may hold one")
				case id.Name == "newOwner" && !start[id]:
					report(fn, id, "newOwner is for serve's go statement only: another goroutine would have the owner")
				}
			}

			if d, ok := n.(*ast.FuncDecl); ok {
				self = ""
				if strings.HasPrefix(fn, "owner.") && len(d.Recv.List[0].Names) == 1 {
					self = d.Recv.List[0].Names[0].Name
				}
			}
			if g, ok := n.(*ast.GoStmt); ok && !known[g] && (darwinOnly || strings.HasPrefix(fn, "owner.")) {
				report(fn, g, "starts a goroutine: only serve and backend.look may, one each")
			}
			if !strings.HasPrefix(fn, "owner.") {
				return
			}
			switch v := n.(type) {
			case *ast.CallExpr:
				if s, ok := v.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "look" {
					for _, arg := range v.Args {
						if mentions(arg, self) {
							report(fn, arg, "gives the helper goroutine something of the owner's")
						}
					}
				}
			case *ast.FuncLit:
				if !called[v] && mentions(v, self) {
					report(fn, v, "hands on a function literal that uses the owner")
				}
			case *ast.SelectorExpr:
				if x, name, _, ok := qualified(v); ok && x == self && methods[name] && !called[v] {
					report(fn, v, "uses the owner's method "+name+" as a value, so it can be called anywhere")
				}
			case *ast.Ident:
				if v.Name == self && !based[v] && !named[v] {
					report(fn, v, "hands on the owner")
				}
			}
		})
	}

	backend := func(detail string) {
		out = append(out, finding{File: "watch/backend_darwin.go", Line: 1, Rule: rule, Detail: detail})
	}
	if starts != 1 {
		backend(strconv.Itoa(starts) + " statements in serve start the owner, want exactly 1: go newOwner(...).run()")
	}
	if helpers != 1 {
		backend(strconv.Itoa(helpers) + " functions backend.look start the helper goroutine, want exactly 1")
	}
	for _, name := range sortedKeys(ownerCalls) {
		for _, fn := range ownerCalls[name] {
			switch n := used[name+" in "+fn]; {
			case n == 0:
				backend("ownerCalls lets " + fn + " use " + name + ", and it does not: a stale entry")
			case n > 1 && slices.Contains(calledOnce, name):
				backend(fn + " calls " + name + " " + strconv.Itoa(n) + " times, want once")
			}
		}
	}
	return out
}

// guardedName returns the name ownerCalls knows n by, or "".
func guardedName(n ast.Node, sys, osNames map[string]bool, named map[ast.Node]bool) string {
	switch v := n.(type) {
	case *ast.SelectorExpr:
		pkg, name, _, ok := qualified(v)
		switch {
		case ok && sys[pkg] && slices.Contains(descriptorNames, name):
			return name
		case ok && osNames[pkg] && slices.Contains(osDescriptorNames, name):
			return "os." + name
		case v.Sel.Name == "register": // whatever it is called on
			return "register"
		}
	case *ast.Ident:
		if (v.Name == "kevent" || v.Name == "serve") && !named[v] {
			return v.Name
		}
	}
	return ""
}

func orNobody(fns []string) string {
	if len(fns) == 0 {
		return "nobody"
	}
	return strings.Join(fns, ", ")
}

// ownerStart returns the newOwner of "go newOwner(...).run()", or nil.
func ownerStart(st ast.Stmt) *ast.Ident {
	g, ok := st.(*ast.GoStmt)
	if !ok {
		return nil
	}
	run, ok := g.Call.Fun.(*ast.SelectorExpr)
	if !ok || run.Sel.Name != "run" {
		return nil
	}
	made, ok := run.X.(*ast.CallExpr)
	if !ok {
		return nil
	}
	id, ok := made.Fun.(*ast.Ident)
	if !ok || id.Name != "newOwner" {
		return nil
	}
	return id
}

type problem struct {
	at   ast.Node
	what string
}

// helperProblems holds backend.look to one form: it takes paths, keeps the
// backend's stat in a local, and starts one function literal that takes nothing.
// It returns that go statement, and every name in the literal that is not for
// the helper.
func helperProblems(fn *ast.FuncDecl) (*ast.GoStmt, []problem) {
	const form = "must take one []string, keep the backend's stat in a local and start one function literal without arguments"
	bad := []problem{{fn, form}}
	params := fn.Type.Params.List
	if fn.Body == nil || len(fn.Body.List) != 2 || len(fn.Recv.List[0].Names) != 1 || len(params) != 1 || len(params[0].Names) != 1 {
		return nil, bad
	}
	b, paths := fn.Recv.List[0].Names[0].Name, params[0].Names[0].Name
	slice, ok := params[0].Type.(*ast.ArrayType)
	if !ok || slice.Len != nil {
		return nil, bad
	}
	if elem, ok := slice.Elt.(*ast.Ident); !ok || elem.Name != "string" {
		return nil, bad
	}
	keep, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || keep.Tok != token.DEFINE || len(keep.Lhs) != 1 || len(keep.Rhs) != 1 {
		return nil, bad
	}
	if x, name, _, ok := qualified(keep.Rhs[0]); !ok || x != b || name != "stat" {
		return nil, bad
	}
	g, ok := fn.Body.List[1].(*ast.GoStmt)
	if !ok || len(g.Call.Args) != 0 {
		return nil, bad
	}
	lit, ok := g.Call.Fun.(*ast.FuncLit)
	if !ok {
		return nil, bad
	}

	// A local holds only what the names that are allowed here can give it.
	locals := map[string]bool{"_": true, paths: true}
	declare := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok {
			locals[id.Name] = true
		}
	}
	declare(keep.Lhs[0])
	skip := map[ast.Node]bool{} // the y of an x.y, a field in a literal, and a backend that is used well
	var out []problem
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if v.Tok == token.DEFINE {
				for _, e := range v.Lhs {
					declare(e)
				}
			}
		case *ast.RangeStmt:
			if v.Tok == token.DEFINE {
				declare(v.Key)
				declare(v.Value)
			}
		case *ast.ValueSpec:
			for _, id := range v.Names {
				declare(id)
			}
		case *ast.CompositeLit:
			if _, ok := v.Type.(*ast.Ident); ok {
				for _, e := range v.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						skip[kv.Key] = true
					}
				}
			}
		case *ast.UnaryExpr:
			if x, name, _, ok := qualified(v.X); ok && v.Op == token.ARROW && x == b && name == "cmds" {
				out = append(out, problem{v, "the helper goroutine takes a command, which is the owner's to do"})
			}
		case *ast.SelectorExpr:
			skip[v.Sel] = true
			if x, ok := v.X.(*ast.Ident); ok && x.Name == b {
				skip[x] = slices.Contains(helperFields, v.Sel.Name)
				if !skip[x] {
					skip[x] = true
					out = append(out, problem{v, "the helper goroutine uses the backend's " + v.Sel.Name})
				}
			}
		case *ast.Ident:
			if !skip[v] && !locals[v.Name] && !slices.Contains(helperNames, v.Name) {
				out = append(out, problem{v, "the helper goroutine uses " + v.Name + ": it may only stat its paths and send them back"})
			}
		}
		return true
	})
	return g, out
}

// returnsNew reports a body that is "return &T{...}" and nothing else.
func returnsNew(fn *ast.FuncDecl) bool {
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	ref, ok := ret.Results[0].(*ast.UnaryExpr)
	if !ok || ref.Op != token.AND {
		return false
	}
	_, ok = ref.X.(*ast.CompositeLit)
	return ok
}

func mentions(n ast.Node, self string) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == self {
			found = true
		}
		return !found
	})
	return found
}

func TestOneGoroutineOwnsTheDarwinDescriptors(t *testing.T) {
	files := loadModule(t)
	requireScanned(t, nonTest(files), "watch/watch.go", "watch/backend_darwin.go")
	if got := ownerFindings(t, files); len(got) != 0 {
		t.Fatalf("a descriptor of the darwin backend can be used by two goroutines:\n%s", format(got))
	}
}

// soundBackend is a small backend that keeps every rule and uses every entry of
// ownerCalls.
const soundBackend = `package watch

import (
	"os"
	"syscall"
)

type command struct {
	links []string
	reply chan error
}

type backend struct {
	kq   chan int
	cmds chan command
	done chan struct{}
	stat func(string) error
}

func newBackend() (*backend, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	if _, err := kevent(kq, syscall.EV_ADD); err != nil {
		_ = syscall.Close(kq)
		return nil, err
	}
	return serve(kq), nil
}

func kevent(kq, flags int) (int, error) {
	return syscall.Kevent(kq, nil, nil, nil)
}

func serve(kq int) *backend {
	b := &backend{}
	go newOwner(b, kq).run()
	return b
}

func (b *backend) wake() { kevent(<-b.kq, 0) }

func (b *backend) Close() error {
	b.wake()
	return nil
}

func (b *backend) look(links []string) {
	stat := b.stat
	go func() {
		c := command{reply: make(chan error, 1)}
		for _, path := range links {
			if err := stat(path); err == nil || !leadsNowhere(err) {
				c.links = append(c.links, path)
			}
		}
		select {
		case b.cmds <- c:
			b.wake()
		case <-b.done:
		}
	}()
}

func leadsNowhere(err error) bool { return os.IsNotExist(err) }

type owner struct {
	b    *backend
	kq   int
	open map[int]string
}

func newOwner(b *backend, kq int) *owner {
	return &owner{b: b, kq: kq, open: map[int]string{}}
}

func (o *owner) run() {
	defer o.teardown()
	o.reopen("p")
	kevent(o.kq, 0)
}

func (o *owner) teardown() {
	defer func() { o.open = nil }()
	for fd := range o.open {
		_ = syscall.Close(fd)
	}
}

func (o *owner) reopen(path string) {
	list, _ := os.ReadDir(path)
	each(len(list), func(i int) { _ = i })
	o.close(3)
	o.openWatched(path)
	links := []string{path}
	o.b.look(links)
}

func (o *owner) close(fd int) { _ = syscall.Close(fd) }

func (o *owner) openWatched(path string) {
	fd, err := syscall.Open(path, syscall.O_EVTONLY, 0)
	if err == nil && o.register(fd) != nil {
		_ = syscall.Close(fd)
	}
}

func (o *owner) register(fd int) error {
	_, err := kevent(o.kq, syscall.EV_ADD)
	return err
}

type watcher struct{ add, close func(string) error }

func (w *watcher) arm(p string) {
	w.add(p)
	w.close(p)
}

func each(n int, f func(int)) {}
`

func TestTheOwnerGuardActuallyDetectsASecondGoroutine(t *testing.T) {
	const at = "watch/backend_darwin.go"
	if got := ownerFindings(t, []file{snippet(t, at, soundBackend)}); len(got) != 0 {
		t.Fatalf("a backend that keeps every rule was reported:\n%s", format(got))
	}

	// Each case changes the sound backend in one place: old becomes new, or new
	// is added at the end. want is what the findings must say, one for each part
	// between " && ".
	const helped = "\t\tfor _, path := range links {\n"
	for _, c := range []struct{ name, old, new, want string }{
		{"a close in a backend method", "\tb.wake()\n\treturn", "\tsyscall.Close(<-b.kq)\n\treturn", "backend.Close): one-owner: Close is for"},
		{"a close in a function", "", "func drop(fd int) { syscall.Close(fd) }", "drop): one-owner: Close is for"},
		{"a close in another method of the owner", "o.close(3)", "syscall.Close(3)", "owner.reopen): one-owner: Close is for"},
		{"a close kept as a value", "", "var closeFD = syscall.Close", "Close is for"},
		{"a close handed on where it may be called", "{ _ = syscall.Close(fd) }\n\nfunc (o *owner) openW", "{\n\tsyscall.Close(fd)\n\tf := syscall.Close\n\tf(fd)\n}\n\nfunc (o *owner) openW", "Close is used as a value"},
		{"a close started with go", "\t\t_ = syscall.Close(kq)\n", "\t\tsyscall.Close(kq)\n\t\tgo syscall.Close(kq)\n", "Close in a go statement && newBackend): one-owner: starts a goroutine"},
		{"a close in a closure started with go", "\t\t_ = syscall.Close(kq)\n", "\t\tsyscall.Close(kq)\n\t\tgo func() { syscall.Close(kq) }()\n", "Close in a go statement && newBackend): one-owner: starts a goroutine"},
		{"a close in a closure handed on", "\t\t_ = syscall.Close(kq)\n", "\t\tsyscall.Close(kq)\n\t\teach(1, func(int) { syscall.Close(kq) })\n", "Close in a go statement or in a function literal"},
		{"an open", "", "func peek(p string) { syscall.Open(p, 0, 0) }", "Open is for"},
		{"a dup", "", "func (o *owner) copy(fd int) { syscall.Dup(fd) }", "Dup is for nobody"},
		{"a second kqueue", "", "func other() { syscall.Kqueue() }", "Kqueue is for"},
		{"a system call by its number", "", "func raw(fd uintptr) { syscall.Syscall(6, fd, 0, 0) }", "Syscall is for nobody"},
		{"an os.File on a descriptor", "", "func wrap(fd int) { os.NewFile(uintptr(fd), \"\") }", "os.NewFile is for nobody"},
		{"an os.Open", "", "func read(p string) { os.Open(p) }", "os.Open is for nobody"},
		{"an os.OpenFile", "", "func read(p string) { os.OpenFile(p, 0, 0) }", "os.OpenFile is for nobody"},
		{"EV_ADD in a backend method", "kevent(<-b.kq, 0)", "kevent(<-b.kq, syscall.EV_ADD)", "backend.wake): one-owner: EV_ADD is for"},
		{"a change to the kqueue from elsewhere", "", "func (b *backend) poke() { kevent(<-b.kq, 1) }", "kevent is for"},
		{"a second caller of register", "o.close(3)", "o.register(3)", "owner.reopen): one-owner: register is for"},
		{"a second register in openWatched", "if err == nil &&", "if o.register(fd); err == nil &&", "calls register 2 times"},
		{"a second go statement in serve", "\tgo newOwner(b, kq).run()\n", "\tgo newOwner(b, kq).run()\n\tgo newOwner(b, kq).run()\n", "2 statements in serve start the owner"},
		{"a second go statement elsewhere", "", "func again(b *backend) { go newOwner(b, 3).run() }", "again): one-owner: newOwner is for && again): one-owner: starts a goroutine"},
		{"an owner for each turn of a loop", "", "func many(b *backend) { for { newOwner(b, 3).run() } }", "newOwner is for"},
		{"a kqueue served twice", "\treturn serve(kq), nil\n", "\tserve(kq)\n\treturn serve(kq), nil\n", "calls serve 2 times"},
		{"an owner kept in the backend", "type backend struct {\n", "type backend struct {\n\town *owner\n", "names the owner's type"},
		{"a function that takes the owner", "", "func help(o *owner) { o.close(3) }", "names the owner's type"},
		{"a method expression", "", "var shut = (*owner).close", "names the owner's type"},
		{"a constructor that keeps the owner", "\treturn &owner{b: b, kq: kq, open: map[int]string{}}\n", "\to := &owner{b: b, kq: kq}\n\tkeep(o)\n\treturn o\n", "returns a new &owner{}"},
		{"a goroutine in a method of the owner", "\to.close(3)\n", "\tgo o.close(3)\n", "starts a goroutine"},
		{"the owner handed on", "\to.close(3)\n", "\tkeep(o)\n", "hands on the owner"},
		{"a method handed on", "\to.close(3)\n", "\tkeep(o.close)\n", "method close as a value"},
		{"a method kept outside", "\to.close(3)\n", "\to.b.f = o.close\n", "method close as a value"},
		{"a method kept in a local", "\to.close(3)\n", "\tf := o.close\n\tf(3)\n", "method close as a value"},
		{"a method kept in a declared local", "\to.close(3)\n", "\tvar f = o.close\n\tf(3)\n", "method close as a value"},
		{"a method assigned to a name of the package", "\to.close(3)\n", "\t{\n\t\tf := 0\n\t\t_ = f\n\t}\n\tf = o.close\n", "method close as a value"},
		{"a method returned", "", "func (o *owner) closer() func(int) { return o.close }", "method close as a value"},
		{"a literal that uses the owner", "func(i int) { _ = i }", "func(i int) { o.close(i) }", "hands on a function literal"},
		{"a helper that opens a file", helped, helped + "\t\t\tsyscall.Open(path, 0, 0)\n", "backend.look): one-owner: Open is for && helper goroutine uses syscall"},
		{"a helper that opens a file through os", helped, helped + "\t\t\tos.Open(path)\n", "backend.look): one-owner: os.Open is for && helper goroutine uses os"},
		{"a helper that closes a number", helped, helped + "\t\t\tsyscall.Close(3)\n", "backend.look): one-owner: Close is for && helper goroutine uses syscall"},
		{"a helper that asks about a number", helped, helped + "\t\t\tsyscall.Fstat(3, nil)\n", "helper goroutine uses syscall"},
		{"a helper that calls a function of the package", helped, helped + "\t\t\thasName(3)\n", "helper goroutine uses hasName"},
		{"a helper that calls a method of the owner", helped, helped + "\t\t\tnewOwner(b, 3).close(3)\n", "backend.look): one-owner: newOwner is for && helper goroutine uses newOwner && helper goroutine uses b"},
		{"a helper that calls a method of an owner the backend keeps", helped, helped + "\t\t\tb.own.close(3)\n", "helper goroutine uses the backend's own"},
		{"a helper that registers", helped, helped + "\t\t\tb.own.register(3)\n", "backend.look): one-owner: register is for && helper goroutine uses the backend's own"},
		{"a helper that takes the kqueue", helped, helped + "\t\t\tkq := <-b.kq\n\t\t\t_ = kq\n", "helper goroutine uses the backend's kq"},
		{"a helper that reads the backend's stat", helped, helped + "\t\t\tb.stat(path)\n", "helper goroutine uses the backend's stat"},
		{"a helper that takes a command", helped, helped + "\t\t\tc = <-b.cmds\n", "helper goroutine takes a command"},
		{"a helper that copies the backend", helped, helped + "\t\t\tx := b\n\t\t\tx.kq = nil\n", "helper goroutine uses b:"},
		{"a helper that starts another goroutine", helped, helped + "\t\t\tgo b.wake()\n", "backend.look): one-owner: starts a goroutine"},
		{"a helper that gets a map of the owner's", "look(links []string)", "look(links map[int]string)", "must take one []string && backend.look): one-owner: starts a goroutine && 0 functions backend.look"},
		{"a helper that gets a number", "look(links []string)", "look(links []string, fd int)", "must take one []string && backend.look): one-owner: starts a goroutine && 0 functions backend.look"},
		{"a helper that stats with another function", "stat := b.stat", "stat := b.other", "must take one []string && backend.look): one-owner: starts a goroutine && 0 functions backend.look"},
		{"a helper that is given the owner's own slice", "o.b.look(links)", "o.b.look(o.names)", "gives the helper goroutine something of the owner's"},
		{"a third goroutine of the backend", "", "func (b *backend) poll() { go b.wake() }", "backend.poll): one-owner: starts a goroutine"},
		{"a dot-import", "\t\"os\"\n", "\t\"os\"\n\t. \"golang.org/x/sys/unix\"\n", "dot-import"},
		{"an import of unsafe", "\t\"os\"\n", "\t\"os\"\n\t\"unsafe\"\n", "imports unsafe"},
		{"a stale entry", "\to.reopen(\"p\")\n\tkevent(o.kq, 0)\n", "\to.reopen(\"p\")\n", "lets owner.run use kevent, and it does not"},
	} {
		src := soundBackend + c.new + "\n"
		if c.old != "" {
			if n := strings.Count(soundBackend, c.old); n != 1 {
				t.Errorf("%s: the text to change is there %d times, want 1", c.name, n)
				continue
			}
			src = strings.Replace(soundBackend, c.old, c.new, 1)
		}
		got := ownerFindings(t, []file{snippet(t, at, src)})
		wants := strings.Split(c.want, " && ")
		missing := slices.ContainsFunc(wants, func(want string) bool {
			return !slices.ContainsFunc(got, func(g finding) bool { return strings.Contains(g.String(), want) })
		})
		if len(got) != len(wants) || missing {
			t.Errorf("%s: want %d findings that say %q, got:\n%s", c.name, len(wants), wants, format(got))
		}
	}
}

// The files the rule covers: everything in watch/ a darwin build compiles, under
// any name and through either package.
func TestTheOwnerGuardReadsEveryDarwinFileOfWatch(t *testing.T) {
	const viaUnix = "package watch\nimport \"golang.org/x/sys/unix\"\nfunc f(fd int) { unix.Close(fd) }\n"
	const started = "package watch\nfunc f() { go g() }\n"
	const renamed = "package watch\nimport sys \"syscall\"\nfunc f(fd int) { sys.Close(fd) }\n"
	for _, c := range []struct {
		name, rel, src string
		want           int
	}{
		{"a file for every system", "watch/zz.go", viaUnix, 1},
		{"a renamed import", "watch/zz_darwin.go", renamed, 1},
		{"a unix build line", "watch/zz.go", "//go:build unix\n\n" + renamed, 1},
		{"a file for a higher amd64 level", "watch/zz_darwin.go", "//go:build amd64.v3\n\n" + viaUnix, 1},
		{"a file without a higher amd64 level", "watch/zz_darwin_amd64.go", "//go:build !amd64.v3\n\n" + viaUnix, 1},
		{"a file for a higher arm64 level", "watch/zz_darwin.go", "//go:build arm64.v9.0\n\n" + viaUnix, 1},
		{"a file without a higher arm64 level", "watch/zz_darwin_arm64.go", "//go:build !arm64.v9.0\n\n" + viaUnix, 1},
		{"a file for a v9 level without the v8 levels it leaves out", "watch/zz_darwin.go", "//go:build arm64.v9.0 && !arm64.v8.6\n\n" + viaUnix, 1},
		{"a file for the race detector", "watch/zz_darwin.go", "//go:build race\n\n" + viaUnix, 1},
		{"a file without the race detector", "watch/zz_darwin.go", "//go:build !race\n\n" + viaUnix, 1},
		{"a package below watch/", "watch/sub/zz.go", viaUnix, 1},
		{"a goroutine in a darwin file", "watch/zz_darwin.go", started, 1},
		{"a goroutine in a file for every system", "watch/zz.go", started, 0},
		{"a linux file", "watch/zz_linux.go", viaUnix, 0},
		{"a test file", "watch/zz_darwin_test.go", viaUnix, 0},
		{"another package", "ports/zz.go", viaUnix, 0},
	} {
		got := ownerFindings(t, []file{snippet(t, "watch/backend_darwin.go", soundBackend), snippet(t, c.rel, c.src)})
		if len(got) != c.want {
			t.Errorf("%s: %d findings, want %d:\n%s", c.name, len(got), c.want, format(got))
		}
	}
}
