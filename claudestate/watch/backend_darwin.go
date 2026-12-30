//go:build darwin

package watch

// The darwin backend: a kqueue with an open descriptor on every watched path.
//
// One goroutine, the owner, does every open, every registration, every read of
// the kqueue and every close. Callers send it commands and wait for the reply.
// Only the request to look at lost links again is no command and has no reply:
// what is found then comes as an event.
//
// A lost link is a symlink that led nowhere. A second goroutine looks at those,
// because a stat waits as long as the file system does, and Verify asks for one
// again and again. It only calls stat on paths, and its answer is a command to
// the owner. There is at most one, and none while no link is lost. A listing of a
// directory still follows each link in it on the owner.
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
// The source guard TestOneGoroutineOwnsTheDarwinDescriptors, in internal/audit,
// holds that one goroutine does all this. The stress test behind the build tag
// watchstress runs the real watcher against changing directories, and CI runs it
// on macOS.
//
// kqueue reports a change to the object behind a descriptor. For a directory
// that is a name added, removed or renamed, not a write to a file in it. So
// each file in a watched directory gets a descriptor of its own, and the
// directory is listed again when its names change.

import (
	"cmp"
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

// command is one Add, one Remove, one retry or the answer to a look at the lost
// links. Both channels have room for one value, so the owner never waits for a
// caller. Nobody reads the reply to an answer.
type command struct {
	path   string
	remove bool
	looked bool              // has no path, but links
	links  []string          // the lost links that lead somewhere now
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
	// lost holds a value while a link may have to be followed again, in the same
	// way. retryScans takes it and asks for a look, and the owner puts it back at
	// the start of that look if a link is still lost.
	lost chan struct{}
	// asked holds a value from a request for a look at the lost links until that
	// look starts. Only retryScans puts it there, so a link that leads nowhere for
	// good costs one look for each Verify.
	asked chan struct{}
	// looking holds a value from the start of a look at the lost links until the
	// owner has dealt with its answer. No other look starts meanwhile.
	looking chan struct{}
	// kq holds the kqueue's number while it is open. A caller takes it to wake
	// the owner and puts it back; the owner takes it for good before closing
	// the kqueue. So nobody can wake a number that has been closed and reused.
	kq   chan int
	done chan struct{}                               // closed last, when every descriptor is closed
	stat func(string) (identity, fs.FileInfo, error) // identityOf; a test replaces it before the first command
	// open is nil, and then openWatched calls syscall.Open. Only a test sets it,
	// before the first command. Only openWatched may call it, on the owner.
	open func(path string) (int, error)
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
		Events:  make(chan rawEvent),
		Errors:  make(chan error),
		cmds:    make(chan command, 1),
		quit:    make(chan struct{}, 1),
		stale:   make(chan struct{}, 1),
		lost:    make(chan struct{}, 1),
		asked:   make(chan struct{}, 1),
		looking: make(chan struct{}, 1),
		kq:      make(chan int, 1),
		done:    make(chan struct{}),
		stat:    identityOf,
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
// waits for that, and returns the ones that failed again.
//
// It also asks for another look at every link that led nowhere, and does not wait
// for that. Such a link can lead nowhere for ever, and a look at it lasts as long
// as its file system takes to answer. The look starts after this call, also when
// another one is running or the owner is busy. What is found comes as an event for
// the directory. So does a link that leads somewhere and cannot be watched: the
// directory has to be listed again then, and the next call does that.
//
// So with no listing to make up for it never waits for the owner, and with no such
// link either it asks nothing of it.
func retryScans(b *backend) (failed []failedPath) {
	select {
	case <-b.stale:
		c := command{retry: make(chan []failedPath, 1), reply: make(chan error, 1)}
		if b.do(c) != nil {
			return nil // the backend has ended, and nothing is watched
		}
		failed = <-c.retry
	default:
	}
	select {
	case <-b.lost:
		mark(b.asked) // before the wake, so the owner finds it
		b.wake()
	default:
	}
	return failed
}

// look starts a goroutine that follows links and sends the owner those that lead
// somewhere now, or fail in another way. It sends an answer without any as well.
// It uses the paths and nothing of the owner's.
//
// While the backend runs, a stat that does not return holds back every other look
// as well. Close does not wait for it. After Close it keeps only this goroutine,
// which starts no other stat and ends when the call returns.
func (b *backend) look(links []string) {
	stat := b.stat
	go func() {
		c := command{looked: true, reply: make(chan error, 1)}
		for _, path := range links {
			select {
			case <-b.done:
				return
			default:
			}
			if _, _, err := stat(path); err == nil || !leadsNowhere(err) {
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

// mark puts a value into a channel that has room for one, unless it is there.
func mark(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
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
	// lost: this is a symlink, and at the last look it led nowhere. fd may still
	// be open on the file it led to before. A link to something that is there and
	// cannot be opened is not lost.
	lost bool
	// link: the entry was a symlink when it was last found to lead to what fd is
	// open on.
	link bool
}

// target is one path given to Add. Its descriptors are its own: two targets
// that reach one file each open it.
type target struct {
	self    *watched
	entries map[string]*watched // by name; nil when the target is a file
	// stale: the directory changed and the listing that followed did not
	// finish. entries can lack a file, and nothing would report its rewrites.
	stale bool
	// unsaid: an entry changed and failed in the same look. The directory is
	// reported when nothing in it fails any more.
	unsaid bool
}

// owner is the goroutine that owns every descriptor. Nothing here is touched
// by another goroutine.
type owner struct {
	b       *backend
	kq      int
	targets map[string]*target
	open    map[int]*watched // every open descriptor, by number
	// followed has the target of each link that the running look is about.
	followed map[string]*target

	// What the consumer has not taken yet. A name waits there once, however
	// often it changes meanwhile.
	names  []string
	queued map[string]bool
	errs   []error
}

func newOwner(b *backend, kq int) *owner {
	return &owner{b: b, kq: kq, targets: map[string]*target{}, open: map[int]*watched{}, queued: map[string]bool{}}
}

func (o *owner) run() {
	defer o.teardown()
	buf := make([]syscall.Kevent_t, batchSize)
	failed := false
	for {
		if !o.deliver() || failed {
			return
		}
		// A request that comes during a look stays until that has ended. The look
		// can have passed a link that leads somewhere now.
		var asked chan struct{}
		if len(o.b.looking) == 0 {
			asked = o.b.asked
		}
		select {
		case c := <-o.b.cmds:
			c.reply <- o.command(c)
			continue
		case <-asked:
			o.followLinks()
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
	case c.looked:
		o.found(c.links)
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
	_, _, err = o.scan(t)
	if _, one := err.(entryError); one {
		// The others are watched. The next retry tries again, and its caller hears
		// what still fails: an error here would say that nothing is watched.
		t.stale = true
		mark(o.b.stale)
		return nil
	}
	if err != nil {
		o.release(path)
	}
	return err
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
		if o.b.open != nil {
			fd, err = o.b.open(path)
		} else {
			// O_NONBLOCK: the path may have become a pipe since it was looked at.
			fd, err = syscall.Open(path, syscall.O_EVTONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
		}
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
	changed, failed, err := o.relist(t)
	for _, path := range append(changed, failed...) {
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

// say reports a directory in which an entry had changed and failed, once nothing
// fails any more. A file can have been rewritten while it had no descriptor,
// after the consumer had read it.
func (o *owner) say(t *target) {
	if t.unsaid {
		t.unsaid = false
		o.report(t.self.path)
	}
}

// retry lists every stale target again and returns the ones that failed again. It
// reports a directory once for what changed in it, also when another entry failed:
// that can last, and the changed ones are watched already. An entry that changed
// and failed is reported when the whole listing succeeds. A retry that finds
// nothing new reports nothing.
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
		changed, partly, err := o.relist(t)
		t.unsaid = t.unsaid || len(partly) > 0
		if len(changed) > 0 {
			o.report(path)
		}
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
func (o *owner) relist(t *target) (changed, failed []string, err error) {
	if id, _, statErr := identityOf(t.self.path); statErr != nil || id != t.self.id {
		// The path names nothing now, or another directory. That one's files
		// are not this target's.
		err = errMoved
	} else {
		changed, failed, err = o.scan(t)
	}
	if t.stale = err != nil; t.stale {
		mark(o.b.stale)
	}
	return changed, failed, err
}

// followLinks starts a look at the lost links of every target. None may be
// running.
//
// Nothing else looks at such a link while its directory does not change. If it
// has no descriptor, or another file now has its file's path, the kernel reports
// nothing either. So the file it leads to is watched from the next look on, and
// not from the moment it is there.
//
// The owner itself calls nothing here that can wait for a file system. A kept file
// that loses its last name is not looked for: the kernel reports that, and the
// listing that follows closes the descriptor.
func (o *owner) followLinks() {
	var links []string
	o.followed = map[string]*target{}
	for _, path := range slices.Sorted(maps.Keys(o.targets)) {
		t := o.targets[path]
		for _, name := range slices.Sorted(maps.Keys(t.entries)) {
			if e := t.entries[name]; e.lost {
				links = append(links, e.path)
				o.followed[e.path] = t
			}
		}
	}
	if len(links) == 0 {
		return
	}
	mark(o.b.lost)
	mark(o.b.looking)
	o.b.look(links)
}

// found brings the entries of links up to date that led nowhere and do not any
// more. It reports a directory once if any of them changed.
//
// The answer can be old. A link counts only if the target it was looked at for is
// still there. Another one at that path followed its own links when it was added,
// and those that are lost wait for the next Verify. That is so as well when the
// same directory was released and added again. A listing can have made the entry
// anew meanwhile, and the answer still counts for it. The path must still name the
// target's directory, and the entry must be there and lost. And its name must still
// be a symlink's: if anything else has it now, or nothing, the directory's own
// event brings the listing that finds out.
//
// This runs on the owner. If the file system stops answering between the look and
// this, everything waits for it, as for any entry of a listing.
//
// A link that fails makes the target stale. That is reported once, because only
// the next Verify can say that the directory is not fully watched, and the report
// leads to one. It does not hold up the others: they are watched already, and it
// can fail for a long time.
func (o *owner) found(links []string) {
	for _, path := range links {
		dir, name := filepath.Dir(path), filepath.Base(path)
		t := o.targets[dir]
		if t == nil || t != o.followed[path] || t.entries[name] == nil || !t.entries[name].lost {
			continue
		}
		if id, _, err := identityOf(dir); err != nil || id != t.self.id {
			continue // its links cannot be reached by this path now
		}
		if li, err := os.Lstat(path); err != nil || li.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		changed, err := o.refresh(t, name, path, true)
		if changed || err != nil && !t.stale {
			o.report(dir)
		}
		if err != nil {
			t.unsaid = t.unsaid || changed
			t.stale = true
			mark(o.b.stale)
		}
	}
	o.followed = nil
	<-o.b.looking
}

// entryError is an error on one entry of a directory. It says nothing about the
// others.
type entryError struct{ error }

func (e entryError) Unwrap() error { return e.error }

// ofAll reports an error on one entry that is about the whole directory. Without
// descriptors no other entry can be opened. And only a directory that may not be
// searched gives a permission error here: refresh deals with any other.
func ofAll(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, fs.ErrPermission)
}

// scan lists a directory target and brings its entries up to date. It returns
// the paths that changed, those that changed and also failed, and an error. An
// error on one entry does not stop the others. The first one is returned, as an
// entryError, unless there is one about the whole directory.
func (o *owner) scan(t *target) (changed, failed []string, err error) {
	list, err := os.ReadDir(t.self.path)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	listed := map[string]fs.FileMode{}
	for _, e := range list {
		names = append(names, e.Name())
		listed[e.Name()] = e.Type()
	}
	for name := range t.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	var all, one error
	for _, name := range slices.Compact(names) {
		path := filepath.Join(t.self.path, name)
		typ, there := listed[name]
		if !there {
			// The listing decides, not a stat: on a volume that ignores case an
			// old spelling still finds the file. A file created since then
			// changes the directory again, and that is another event.
			o.close(t.entries[name])
			delete(t.entries, name)
			changed = append(changed, path)
			continue
		}
		was, err := o.refresh(t, name, path, typ&fs.ModeSymlink != 0)
		switch {
		case was && err != nil:
			failed = append(failed, path)
		case was:
			changed = append(changed, path)
		}
		switch {
		case err == nil:
		case ofAll(err):
			all = cmp.Or(all, err)
		case one == nil:
			one = entryError{err}
		}
	}
	return changed, failed, cmp.Or(all, one)
}

// refresh makes one entry match what its path names now, and reports whether
// that changed anything. An error that leaves open what the path names changes
// nothing: the old descriptor may still be the right one. link says that the entry
// was a symlink when it was listed. If that has changed since, the directory has
// changed too, and is listed again.
//
// An entry that cannot be opened is kept without a descriptor. It is then
// reported once, not at every rescan, and each rescan tries it again.
//
// A symlink that leads nowhere keeps the descriptor on the file it led to, as
// long as that file has a name. The path may lead there again without any event,
// and then only this descriptor reports the file's rewrites. Until then what is
// written to the file is reported under the link's name. That is so as well when
// the link itself was pointed to another path and nothing is there. followLinks
// has the link looked at again. An ordinary file whose name such a link takes is
// not kept: the link never led to it.
func (o *owner) refresh(t *target, name, path string, link bool) (changed bool, err error) {
	old := t.entries[name]
	hadFD := old != nil && old.fd != noFD

	var fresh *watched
	id, fi, statErr := o.b.stat(path)
	switch {
	case statErr != nil: // decided below
	case hadFD && old.id == id:
		changed, old.lost, old.link = old.lost, false, link
		return changed, nil
	case watchable(fi.Mode()):
		fresh, err = o.openWatched(t, path, true)
		if errors.Is(err, fs.ErrPermission) {
			// Either the file may not be read, or a directory on the way to it may
			// not be searched any more. Only the second stops a stat.
			_, _, statErr = o.b.stat(path)
		}
	}
	if fresh == nil {
		li, lerr := os.Lstat(path)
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
		}
		// Something that is a link, or was one when it was listed, can have changed
		// while it was followed. If a file has its name now, the file is watched
		// from the next listing on: the directory was registered before it was
		// listed, so its own event brings one.
		swap := swapped(link, li.Mode(), statErr, err)
		if statErr != nil && !leadsNowhere(statErr) && !swap {
			return false, statErr
		}
		lost := isLost(li.Mode(), statErr, err)
		if lost || swap {
			err = nil // it is no fault of the directory
		}
		if lost {
			mark(o.b.lost)
		}
		if lost && hadFD && old.link && hasName(old.fd) {
			changed, old.lost = !old.lost, true
			return changed, nil
		}
		fresh = &watched{path: path, fd: noFD, of: t, lost: lost}
	}
	if old != nil {
		o.close(old)
	}
	fresh.link = link
	t.entries[name] = fresh
	if unopenable(err) {
		err = nil
	}
	return old == nil || hadFD || fresh.fd != noFD || old.lost != fresh.lost, err
}

// isLost reports whether an entry of this mode is a symlink that leads nowhere.
// The errors are those of the last stat, and of the open that followed a stat
// that succeeded: the file can have gone in between. A permission error of the
// open does not show that, because the file itself may be unreadable.
func isLost(mode fs.FileMode, statErr, openErr error) bool {
	nowhere := statErr != nil || notFollowed(openErr) || leadsNowhere(openErr) && !errors.Is(openErr, fs.ErrPermission)
	return nowhere && mode&fs.ModeSymlink != 0
}

// swapped reports whether a stat or an open failed because the entry changed while
// it was followed. listed says that it was a symlink in the listing, and mode is
// what it is now. The errors are those that isLost gets.
func swapped(listed bool, mode fs.FileMode, statErr, openErr error) bool {
	return (listed || mode&fs.ModeSymlink != 0) && (notFollowed(statErr) || notFollowed(openErr))
}

// hasName reports whether the object fd is open on can still be reached by some
// path. fstat fails for a directory that was removed. An open file that was
// deleted has no links left, and it keeps its space on the disk until it is
// closed.
func hasName(fd int) bool {
	for {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != syscall.EINTR {
			return err == nil && st.Nlink > 0
		}
	}
}

// notFollowed reports EINVAL from a stat or an open. macOS has answered that to a
// stat of a name that was changing between a symlink, a file and nothing. For an
// ordinary file it is an error like any other. EINVAL from the registration is not
// meant: it is about the file that was opened.
func notFollowed(err error) bool {
	var p *fs.PathError
	return errors.As(err, &p) && p.Op != "watch" && errors.Is(p.Err, syscall.EINVAL)
}

// leadsNowhere reports an error that is about a symlink: following it cannot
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
		errors.Is(err, fs.ErrNotExist) || // it had gone, and its name is in use again
		errors.Is(err, errNotWatchable) || // it became a pipe or a device
		errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENXIO) // it became a socket
}
