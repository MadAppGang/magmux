//go:build darwin

package watch

// The darwin backend: a kqueue with an open descriptor on every watched path.
//
// One goroutine, the owner, does every open, every registration, every read of
// the kqueue and every close. Callers send it commands and wait for the reply.
//
// The rule is not about tidiness. A registration on a descriptor takes a
// reference to the open file, and close(2) waits until no such reference is
// left. If one thread registers a descriptor while another closes it, the
// registration can land after the close has already dropped the descriptor's
// registrations. The close then waits for ever, no signal ends it, and the
// process cannot exit. With one goroutine the two can never overlap.
//
// Two rules follow, and the code below keeps both:
//
//   - A descriptor is registered once, right after it was opened. A path that
//     is already watched is compared, never registered again.
//   - A watch ends with a plain close. The kernel drops the registration.
//
// kqueue reports a change to the object behind a descriptor. For a directory
// that is a name added, removed or renamed, not a write to a file in it. So
// each file in a watched directory gets a descriptor of its own, and the
// directory is listed again when its names change.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const (
	noFD      = -1 // a path that is known and has nothing open on it
	batchSize = 64 // kernel events read at once
	wakeIdent = 1  // the one EVFILT_USER event; its filter keeps it apart from descriptor 1
)

// changes is what a file, or a directory given to Add, is watched for. A
// directory inside a watched one is watched for changes to itself only.
const (
	goneChanges = syscall.NOTE_DELETE | syscall.NOTE_RENAME
	allChanges  = goneChanges | syscall.NOTE_WRITE | syscall.NOTE_ATTRIB
)

var (
	errClosed       = errors.New("the watcher is closed")
	errNotWatchable = errors.New("not a file or a directory")
	errMoved        = errors.New("the path no longer names the watched directory")
)

// rawEvent says that something about Name changed. A path under a target is
// spelled the way the target was given to Add.
type rawEvent struct{ Name string }

// command is one Add, one Remove or one retry. Both channels have room for one
// value, so the owner never waits for a caller.
type command struct {
	path   string
	remove bool
	retry  chan []failedPath // set for a retry, which has no path
	reply  chan error
}

// backend is the callers' side. Its methods are safe from any goroutine.
type backend struct {
	Events chan rawEvent // closed when the backend has ended
	Errors chan error    // never closed

	cmds chan command
	quit chan struct{} // room for one: a second Close adds nothing
	// stale holds a value while a target may have to be listed again. The owner
	// puts it there before it reports anything about that target.
	stale chan struct{}
	// kq holds the kqueue's number while it is open. A caller takes it to wake
	// the owner and puts it back; the owner takes it for good before closing
	// the kqueue. So nobody can wake a number that has been closed and reused.
	kq   chan int
	done chan struct{} // closed last, when every descriptor is closed
}

func newBackend() (*backend, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, os.NewSyscallError("kqueue", err)
	}
	syscall.CloseOnExec(kq)
	wake := make([]syscall.Kevent_t, 1)
	syscall.SetKevent(&wake[0], wakeIdent, syscall.EVFILT_USER, syscall.EV_ADD|syscall.EV_CLEAR)
	if _, err := kevent(kq, wake, nil); err != nil {
		_ = syscall.Close(kq)
		return nil, os.NewSyscallError("kevent", err)
	}
	return serve(kq), nil
}

// kevent applies changes and reads into events, and waits only when there is
// something to read into. A signal can interrupt it. It then starts again: a
// change that was applied before the signal is applied twice, which changes
// nothing.
func kevent(kq int, changes, events []syscall.Kevent_t) (int, error) {
	for {
		n, err := syscall.Kevent(kq, changes, events, nil)
		if err != syscall.EINTR {
			return n, err
		}
	}
}

// serve starts the owner of kq.
func serve(kq int) *backend {
	b := &backend{
		Events: make(chan rawEvent),
		Errors: make(chan error),
		cmds:   make(chan command, 1),
		quit:   make(chan struct{}, 1),
		stale:  make(chan struct{}, 1),
		kq:     make(chan int, 1),
		done:   make(chan struct{}),
	}
	b.kq <- kq
	go newOwner(b, kq).run()
	return b
}

// Add watches path: a file, or a directory and what is in it. It follows a
// symlink. A failed Add leaves nothing open.
func (b *backend) Add(path string) error {
	return b.do(command{path: filepath.Clean(path), reply: make(chan error, 1)})
}

// Remove ends the watch on a path given to Add. Every descriptor the watch
// held is closed when it returns.
func (b *backend) Remove(path string) error {
	return b.do(command{path: filepath.Clean(path), remove: true, reply: make(chan error, 1)})
}

// Close ends the backend. It returns when every descriptor is closed and
// Events is closed.
func (b *backend) Close() error {
	select {
	case b.quit <- struct{}{}:
	default:
	}
	b.wake()
	<-b.done
	return nil
}

// retryScans lists again every directory whose last listing did not finish. It
// returns the ones that failed again. With none to list it touches no file and
// does not wait for the owner, which may itself be waiting for a file system.
func retryScans(b *backend) []failedPath {
	select {
	case <-b.stale:
	default:
		return nil
	}
	c := command{retry: make(chan []failedPath, 1), reply: make(chan error, 1)}
	if b.do(c) != nil {
		return nil // the backend has ended, and nothing is watched
	}
	return <-c.retry
}

func (b *backend) do(c command) error {
	select {
	case b.cmds <- c: // queued before the wake, so the owner finds it
	case <-b.done:
		return errClosed
	}
	b.wake()
	select {
	case err := <-c.reply:
		return err
	case <-b.done:
		return errClosed
	}
}

// wake ends the owner's wait in the kernel. A wake that comes while the owner
// is not waiting stays pending and ends its next wait at once.
func (b *backend) wake() {
	select {
	case kq := <-b.kq:
		trigger := make([]syscall.Kevent_t, 1)
		syscall.SetKevent(&trigger[0], wakeIdent, syscall.EVFILT_USER, 0)
		trigger[0].Fflags = syscall.NOTE_TRIGGER
		_, _ = kevent(kq, trigger, nil)
		b.kq <- kq
	case <-b.done:
	}
}

// watched is one path and the descriptor open on it.
type watched struct {
	path string
	fd   int      // noFD when nothing is open
	id   identity // of what fd is open on
	of   *target
}

// target is one path given to Add. Its descriptors are its own: two targets
// that reach one file each open it.
type target struct {
	self    *watched
	entries map[string]*watched // by name; nil when the target is a file
	// stale: the directory changed and the listing that followed did not
	// finish. entries can lack a file, and nothing would report its rewrites.
	stale bool
	// unsaid: a retry found changes and nothing has been reported for them yet.
	unsaid bool
}

// owner is the goroutine that owns every descriptor. Nothing here is touched
// by another goroutine.
type owner struct {
	b       *backend
	kq      int
	stat    func(string) (identity, fs.FileInfo, error) // identityOf; a test replaces it
	targets map[string]*target
	open    map[int]*watched // every open descriptor, by number

	// What the consumer has not taken yet. A name waits there once, however
	// often it changes meanwhile.
	names  []string
	queued map[string]bool
	errs   []error
}

func newOwner(b *backend, kq int) *owner {
	return &owner{b: b, kq: kq, stat: identityOf, targets: map[string]*target{}, open: map[int]*watched{}, queued: map[string]bool{}}
}

func (o *owner) run() {
	defer o.teardown()
	buf := make([]syscall.Kevent_t, batchSize)
	failed := false
	for {
		if !o.deliver() || failed {
			return
		}
		select {
		case c := <-o.b.cmds:
			c.reply <- o.command(c)
			continue
		case <-o.b.quit:
			return
		default:
		}
		n, err := kevent(o.kq, nil, buf)
		if err != nil {
			// Nothing more can be read. Report it, then end.
			o.errs = append(o.errs, os.NewSyscallError("kevent", err))
			failed = true
			continue
		}
		o.collect(buf[:n])
	}
}

// deliver hands over what is waiting, and serves commands while the consumer
// is busy. It reports false when the backend must end.
func (o *owner) deliver() bool {
	for len(o.names) > 0 || len(o.errs) > 0 {
		// A nil channel's case is never chosen.
		var events chan<- rawEvent
		var errs chan<- error
		var name string
		var err error
		if len(o.names) > 0 {
			events, name = o.b.Events, o.names[0]
		}
		if len(o.errs) > 0 {
			errs, err = o.b.Errors, o.errs[0]
		}
		select {
		case events <- rawEvent{Name: name}:
			o.names = o.names[1:]
			delete(o.queued, name)
		case errs <- err:
			o.errs = o.errs[1:]
		case c := <-o.b.cmds:
			c.reply <- o.command(c)
		case <-o.b.quit:
			return false
		}
	}
	return true
}

func (o *owner) teardown() {
	for fd := range o.open {
		_ = syscall.Close(fd)
	}
	_ = syscall.Close(<-o.b.kq)
	close(o.b.Events)
	close(o.b.done)
}

func (o *owner) command(c command) error {
	switch {
	case c.retry != nil:
		c.retry <- o.retry()
	case c.remove:
		o.release(c.path)
	default:
		return o.add(c.path)
	}
	return nil
}

func (o *owner) add(path string) error {
	o.release(path) // a second Add watches what the path names now
	_, fi, err := identityOf(path)
	if err != nil {
		return err
	}
	if !watchable(fi.Mode()) {
		return fmt.Errorf("%s: %w: %s", path, errNotWatchable, fi.Mode().Type())
	}
	t := &target{}
	if t.self, err = o.openWatched(t, path, false); err != nil {
		return err
	}
	o.targets[path] = t
	if !t.self.id.typ.IsDir() {
		return nil
	}
	// The directory is registered before it is listed, so a file created
	// meanwhile is in the listing or in a later event.
	t.entries = map[string]*watched{}
	if _, err := o.scan(t); err != nil {
		o.release(path)
		return err
	}
	return nil
}

// release closes what a target opened. A path that is not a target is fine.
func (o *owner) release(path string) {
	t, ok := o.targets[path]
	if !ok {
		return
	}
	for _, e := range t.entries {
		o.close(e)
	}
	o.close(t.self)
	delete(o.targets, path)
}

func (o *owner) close(w *watched) {
	if w.fd == noFD {
		return
	}
	delete(o.open, w.fd)
	_ = syscall.Close(w.fd)
	w.fd = noFD
}

// watchable reports whether something of this mode may be opened. Opening a
// socket fails, and opening a pipe or a device can have an effect.
func watchable(m fs.FileMode) bool { return m.IsRegular() || m.IsDir() }

// openWatched opens path and registers the new descriptor.
func (o *owner) openWatched(t *target, path string, entry bool) (*watched, error) {
	var fd int
	for {
		var err error
		// O_NONBLOCK: the path may have become a pipe since it was looked at.
		fd, err = syscall.Open(path, syscall.O_EVTONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
		if err == nil {
			break
		}
		if err != syscall.EINTR {
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
	}
	id, err := o.register(fd, entry)
	if err != nil {
		_ = syscall.Close(fd)
		return nil, &fs.PathError{Op: "watch", Path: path, Err: err}
	}
	w := &watched{path: path, fd: fd, id: id, of: t}
	o.open[fd] = w
	return w, nil
}

// register identifies what fd is open on and asks for its changes. fd must
// have been opened just now.
func (o *owner) register(fd int, entry bool) (identity, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return identity{}, err
	}
	id := identity{dev: uint64(st.Dev), ino: st.Ino, ok: true}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
	case syscall.S_IFDIR:
		id.typ = fs.ModeDir
	default:
		return identity{}, errNotWatchable
	}
	add := make([]syscall.Kevent_t, 1)
	syscall.SetKevent(&add[0], fd, syscall.EVFILT_VNODE, syscall.EV_ADD|syscall.EV_CLEAR)
	add[0].Fflags = allChanges
	if entry && id.typ.IsDir() {
		add[0].Fflags = goneChanges
	}
	_, err := kevent(o.kq, add, nil)
	return id, err
}

// collect turns one batch of kernel events into reports.
//
// Every number is looked up before anything is opened or closed. A rescan can
// close a descriptor and open another under the same number, and a number
// later in the batch would then name the wrong path.
func (o *owner) collect(batch []syscall.Kevent_t) {
	var rescan []*target
	for _, ev := range batch {
		w, ok := o.open[int(ev.Ident)]
		if !ok || ev.Filter != syscall.EVFILT_VNODE {
			continue
		}
		gone := ev.Fflags&goneChanges != 0
		// List the directory again when it says its names changed, and when an
		// entry is gone, because another file may have taken its name.
		relist := gone
		if w == w.of.self {
			relist = w.of.entries != nil && ev.Fflags&syscall.NOTE_WRITE != 0
		}
		if gone || !relist {
			o.report(w.path)
		}
		if relist && !slices.Contains(rescan, w.of) {
			rescan = append(rescan, w.of)
		}
	}
	for _, t := range rescan {
		o.rescan(t)
	}
}

func (o *owner) report(path string) {
	if !o.queued[path] {
		o.queued[path] = true
		o.names = append(o.names, path)
	}
}

// rescan reports what changed in a directory target.
func (o *owner) rescan(t *target) {
	changed, err := o.relist(t)
	for _, path := range changed {
		o.report(path)
	}
	switch {
	case errors.Is(err, errMoved), errors.Is(err, fs.ErrNotExist):
		o.report(t.self.path)
	case err != nil:
		o.errs = append(o.errs, err)
	default:
		o.say(t)
	}
}

// say reports a directory in which a retry found changes. A file can have been
// rewritten while it had no descriptor, after the consumer had read it.
func (o *owner) say(t *target) {
	if t.unsaid {
		t.unsaid = false
		o.report(t.self.path)
	}
}

// retry lists every stale target again and returns the ones that failed again.
// One that succeeds reports its directory if anything had been missed.
//
// Such a failure goes to the caller only, never to the consumer. The consumer
// answers a report with a retry, so a failure reported there would repeat for
// as long as its cause lasts.
func (o *owner) retry() []failedPath {
	var failed []failedPath
	for _, path := range slices.Sorted(maps.Keys(o.targets)) {
		t := o.targets[path]
		if !t.stale {
			continue
		}
		changed, err := o.relist(t)
		t.unsaid = t.unsaid || len(changed) > 0
		if err != nil {
			failed = append(failed, failedPath{path: path, err: err})
			continue
		}
		o.say(t)
	}
	return failed
}

// relist scans a directory target if its path still names it, and keeps its
// stale mark true to the result.
func (o *owner) relist(t *target) (changed []string, err error) {
	if id, _, statErr := identityOf(t.self.path); statErr != nil || id != t.self.id {
		// The path names nothing now, or another directory. That one's files
		// are not this target's.
		err = errMoved
	} else {
		changed, err = o.scan(t)
	}
	if t.stale = err != nil; t.stale {
		select {
		case o.b.stale <- struct{}{}:
		default: // it is there already
		}
	}
	return changed, err
}

// scan lists a directory target and brings its entries up to date. It returns
// the paths that changed and the first error; an error on one entry does not
// stop the others.
func (o *owner) scan(t *target) (changed []string, first error) {
	list, err := os.ReadDir(t.self.path)
	if err != nil {
		return nil, err
	}
	var names []string
	listed := map[string]bool{}
	for _, e := range list {
		names = append(names, e.Name())
		listed[e.Name()] = true
	}
	for name := range t.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		path := filepath.Join(t.self.path, name)
		if !listed[name] {
			// The listing decides, not a stat: on a volume that ignores case an
			// old spelling still finds the file. A file created since then
			// changes the directory again, and that is another event.
			o.close(t.entries[name])
			delete(t.entries, name)
			changed = append(changed, path)
			continue
		}
		was, err := o.refresh(t, name, path)
		if was {
			changed = append(changed, path)
		}
		if first == nil {
			first = err
		}
	}
	return changed, first
}

// refresh makes one entry match what its path names now, and reports whether
// that changed anything. An error that leaves open what the path names changes
// nothing: the old descriptor may still be the right one.
//
// An entry that cannot be opened is kept without a descriptor. It is then
// reported once, not at every rescan, and each rescan tries it again.
func (o *owner) refresh(t *target, name, path string) (changed bool, err error) {
	old := t.entries[name]
	hadFD := old != nil && old.fd != noFD

	var fresh *watched
	id, fi, statErr := o.stat(path)
	switch {
	case statErr != nil: // decided below
	case hadFD && old.id == id:
		return false, nil
	case watchable(fi.Mode()):
		fresh, err = o.openWatched(t, path, true)
	}
	if fresh == nil {
		_, lerr := os.Lstat(path)
		switch {
		case errors.Is(lerr, fs.ErrNotExist):
			if old == nil {
				return false, nil
			}
			o.close(old)
			delete(t.entries, name)
			return true, nil
		case lerr != nil:
			return false, lerr
		case statErr != nil && !leadsNowhere(statErr):
			return false, statErr
		}
		fresh = &watched{path: path, fd: noFD, of: t}
	}
	if old != nil {
		o.close(old)
	}
	t.entries[name] = fresh
	if unopenable(err) {
		err = nil
	}
	return old == nil || hadFD || fresh.fd != noFD, err
}

// leadsNowhere reports a stat error that is about a symlink: following it cannot
// succeed until something else changes. The link itself is there.
func leadsNowhere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG)
}

// unopenable reports an error that is about the entry itself, so the rest of
// the directory is still watched and nothing is wrong. Anything else, such as
// no descriptors left, is a fault the caller must hear about.
func unopenable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || // no permission to read it
		errors.Is(err, fs.ErrNotExist) || // a symlink whose file has just gone
		errors.Is(err, errNotWatchable) || // it became a pipe or a device
		errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENXIO) // it became a socket
}
