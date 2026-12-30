package watch

// What the darwin backend must do beyond closing its descriptors: follow a
// path to the object it names now, and end in every state it can be in.

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MadAppGang/magmux/claudestate/model"
	"github.com/MadAppGang/magmux/claudestate/ports"
)

// reported closes one window and returns the paths in it.
func reported(t *testing.T, w *Watcher, clk *ports.FakeClock) []string {
	t.Helper()
	flush(t, clk, base.Add(DefaultWindow))
	return nextEvent(t, w).Paths
}

// requireReported fails unless the next window names exactly want.
func requireReported(t *testing.T, w *Watcher, clk *ports.FakeClock, want ...string) {
	t.Helper()
	got := reported(t, w, clk)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("reported %v, want %v", got, want)
	}
}

// within fails when f has not returned after eventWait.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(eventWait):
		t.Fatalf("%s did not return within %s", what, eventWait)
	}
}

// --- an entry follows its path ----------------------------------------------

// WRONG: a watch that stays on the object an entry used to be. The entry's
// next rewrite is then silent, with no error anywhere.
func TestAReplacedEntryIsWatchedAgain(t *testing.T) {
	for _, c := range []struct {
		name string
		// setup makes the entry in dir. spare is a file outside dir.
		setup   func(t *testing.T, entry, elsewhere string)
		replace func(t *testing.T, entry, elsewhere, spare string)
	}{
		{
			name:    "a file renamed over it",
			setup:   func(t *testing.T, entry, _ string) { rewrite(t, entry, "{}") },
			replace: func(t *testing.T, entry, _, spare string) { renameTo(t, spare, entry) },
		},
		{
			name: "a file renamed over it while the old one has another name",
			setup: func(t *testing.T, entry, elsewhere string) {
				rewrite(t, entry, "{}")
				if err := os.Link(entry, elsewhere); err != nil {
					t.Fatal(err)
				}
			},
			replace: func(t *testing.T, entry, _, spare string) { renameTo(t, spare, entry) },
		},
		{
			name:  "removed and created again",
			setup: func(t *testing.T, entry, _ string) { rewrite(t, entry, "{}") },
			replace: func(t *testing.T, entry, _, _ string) {
				if err := os.Remove(entry); err != nil {
					t.Fatal(err)
				}
				rewrite(t, entry, "{}")
			},
		},
		{
			name: "a symlink whose file is replaced while the link stays",
			setup: func(t *testing.T, entry, elsewhere string) {
				rewrite(t, elsewhere, "{}")
				symlinkTo(t, elsewhere, entry)
			},
			replace: func(t *testing.T, _, elsewhere, spare string) { renameTo(t, spare, elsewhere) },
		},
		{
			name: "a symlink that is pointed at another file",
			setup: func(t *testing.T, entry, elsewhere string) {
				rewrite(t, elsewhere, "{}")
				symlinkTo(t, elsewhere, entry)
			},
			replace: func(t *testing.T, entry, elsewhere, spare string) {
				symlinkTo(t, spare, elsewhere+".link")
				renameTo(t, elsewhere+".link", entry)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tempDir(t)
			dir := mkdir(t, filepath.Join(root, "sessions"))
			entry, elsewhere, spare := filepath.Join(dir, "1.json"), filepath.Join(root, "old"), filepath.Join(root, "spare")
			rewrite(t, spare, "{}")
			c.setup(t, entry, elsewhere)
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))

			c.replace(t, entry, elsewhere, spare)
			requireReported(t, w, clk, entry)
			rewrite(t, entry, "{}") // follows a symlink, so it writes the new object
			requireReported(t, w, clk, entry)
		})
	}
}

// shortDir is a directory whose path leaves room for a socket's name: a socket
// address holds about a hundred bytes, and t.TempDir can use them all.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "w")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if d, err = filepath.EvalSymlinks(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func listenAt(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

func fifoAt(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// WRONG: one entry that cannot be opened failing or blocking the whole
// directory, or being reported again at every change beside it.
func TestEntriesThatCannotBeOpenedDoNotDisturbTheRest(t *testing.T) {
	root := shortDir(t)
	dir := mkdir(t, filepath.Join(root, "d"))
	rec := filepath.Join(dir, "1.json")
	rewrite(t, rec, "{}")
	symlinkTo(t, filepath.Join(root, "nothing"), filepath.Join(dir, "dangling"))
	symlinkTo(t, filepath.Join(dir, "loop"), filepath.Join(dir, "loop"))
	listenAt(t, filepath.Join(dir, "sock"))
	listenAt(t, filepath.Join(root, "sock"))
	symlinkTo(t, filepath.Join(root, "sock"), filepath.Join(dir, "to-sock"))
	fifoAt(t, filepath.Join(dir, "fifo"))
	fifoAt(t, filepath.Join(root, "fifo"))
	symlinkTo(t, filepath.Join(root, "fifo"), filepath.Join(dir, "to-fifo"))
	symlinkTo(t, os.DevNull, filepath.Join(dir, "to-device"))
	secret := filepath.Join(dir, "a-secret") // before the others in a listing
	rewrite(t, secret, "{}")
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}

	w, clk := start(t, roomy)
	within(t, "Arm", func() { mustArm(t, w, spine(dir)) })
	rewrite(t, rec, "{}")
	requireReported(t, w, clk, rec)

	// One that appears later is reported once, and none of them again.
	fifoAt(t, filepath.Join(dir, "later"))
	requireReported(t, w, clk, filepath.Join(dir, "later"))
	next := filepath.Join(dir, "2.json")
	rewrite(t, next, "{}")
	requireReported(t, w, clk, next)
}

func TestAnEntryThatCouldNotBeOpenedIsTriedAgain(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "sessions"))
	real, link := filepath.Join(root, "real"), filepath.Join(dir, "link.json")
	symlinkTo(t, real, link)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))

	rewrite(t, real, "{}") // nothing in dir changes, so nothing is reported yet
	next := filepath.Join(dir, "1.json")
	rewrite(t, next, "{}")
	requireReported(t, w, clk, next, link)
	rewrite(t, real, "{}")
	requireReported(t, w, clk, link)
}

func TestATargetThatIsNoFileOrDirectoryIsRefused(t *testing.T) {
	fifo := filepath.Join(tempDir(t), "fifo")
	fifoAt(t, fifo)
	w, _ := start(t, roomy)
	within(t, "Arm", func() {
		rep := w.Arm([]model.WatchTarget{transcript(fifo)})
		if rep.Armed != 0 || len(rep.Failed) != 1 || !contains(rep.Failed[0].Detail, errNotWatchable.Error()) {
			t.Errorf("Arm of a pipe: %+v", rep)
		}
	})
}

// A directory inside a watched one is watched for its own removal, not for
// what happens in it, and a symlink to a directory is the same.
func TestASubdirectoryReportsItsRemovalOnly(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%v", linked), func(t *testing.T) {
			root := tempDir(t)
			dir := mkdir(t, filepath.Join(root, "jobs"))
			entry := filepath.Join(dir, "sub")
			sub := entry
			if linked {
				sub = filepath.Join(root, "elsewhere")
				symlinkTo(t, sub, entry)
			}
			mkdir(t, sub)
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))

			rewrite(t, filepath.Join(sub, "1.json"), "{}")
			if err := noTimerWithin(clk, quietWait); err != nil {
				t.Fatalf("a write inside a subdirectory was reported: %v", err)
			}
			if err := os.RemoveAll(sub); err != nil {
				t.Fatal(err)
			}
			requireReported(t, w, clk, entry)
		})
	}
}

func TestATargetThatIsASymlinkToADirectoryReportsNewFiles(t *testing.T) {
	root := tempDir(t)
	dir, link := mkdir(t, filepath.Join(root, "real")), filepath.Join(root, "link")
	symlinkTo(t, dir, link)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(link))

	rewrite(t, filepath.Join(dir, "1.json"), "{}")
	requireReported(t, w, clk, filepath.Join(link, "1.json"))
	rewrite(t, filepath.Join(dir, "1.json"), "{}")
	requireReported(t, w, clk, filepath.Join(link, "1.json"))
}

// A moved directory is reported by the path it was armed under, and the files
// of the directory that took its place are not taken for its own.
func TestARenamedTargetIsReportedAndItsSuccessorIsNotListed(t *testing.T) {
	root := tempDir(t)
	dir := filepath.Join(root, "sessions")
	recordsIn(t, dir, "1.json")
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))

	renameTo(t, dir, dir+".moved")
	recordsIn(t, dir, "2.json")
	requireReported(t, w, clk, dir)
	rewrite(t, filepath.Join(dir+".moved", "3.json"), "{}") // the watched object changes again
	requireReported(t, w, clk, dir)
}

// Two targets can reach one object. Each has its own descriptor, so releasing
// one does not blind the other.
func TestReleasingATargetLeavesTheDirectoryAboveItWatching(t *testing.T) {
	jobs := tempDir(t)
	job := mkdir(t, filepath.Join(jobs, "abcd1234"))
	w, clk := start(t, roomy)
	mustArm(t, w, spine(jobs), jobDir(job))
	files := identify(t, job)
	requireDescriptors(t, "as a target and as an entry", files, 2)
	w.Release([]model.WatchTarget{spine(jobs)})
	requireDescriptors(t, "as an entry", files, 1)

	if err := os.Remove(job); err != nil {
		t.Fatal(err)
	}
	requireReported(t, w, clk, job)
}

// --- limits -----------------------------------------------------------------

// WRONG: a file that could not be opened for want of descriptors going
// unwatched without a word.
func TestRunningOutOfDescriptorsLaterIsReportedAndRecovers(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "sessions"))
	spare := recordsIn(t, filepath.Join(root, "spare"), "1.json", "2.json")
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))

	restore := leaveDescriptors(t, 0)
	one, two := filepath.Join(dir, "1.json"), filepath.Join(dir, "2.json")
	renameTo(t, spare[1], one)
	select {
	case ev := <-w.Events():
		if !errors.Is(ev.Err, syscall.EMFILE) {
			t.Errorf("the Event is %+v, want EMFILE", ev)
		}
	case <-time.After(eventWait):
		t.Error("nothing said that the directory could not be read")
	}
	restore()

	renameTo(t, spare[2], two)
	requireReported(t, w, clk, one, two)
	rewrite(t, one, "{}")
	requireReported(t, w, clk, one)
}

// --- a directory that could not be listed -----------------------------------

// WRONG: a file that appeared while its directory could not be listed staying
// without a descriptor. The target counts as held, and the file's rewrites are
// silent until some other name in the directory changes.
func TestAFileMissedByARescanIsWatchedAfterVerify(t *testing.T) {
	for _, c := range []struct {
		name string
		// miss brings missed into dir at a moment when the backend cannot list
		// dir. It leaves the path naming the armed directory again.
		miss func(t *testing.T, w *Watcher, clk *ports.FakeClock, dir, spare, missed string)
	}{
		{
			name: "no descriptors were left",
			miss: func(t *testing.T, w *Watcher, _ *ports.FakeClock, _, spare, missed string) {
				restore := leaveDescriptors(t, 0)
				renameTo(t, spare, missed)
				requireOutOfDescriptors(t, w)
				restore()
			},
		},
		{
			name: "the directory was away",
			miss: func(t *testing.T, w *Watcher, clk *ports.FakeClock, dir, spare, missed string) {
				renameTo(t, dir, dir+".away")
				requireReported(t, w, clk, dir)
				renameTo(t, spare, filepath.Join(dir+".away", filepath.Base(missed)))
				requireReported(t, w, clk, dir)
				renameTo(t, dir+".away", dir)
				requireReported(t, w, clk, dir)
			},
		},
		{
			name: "the directory above it was away",
			miss: func(t *testing.T, w *Watcher, clk *ports.FakeClock, dir, spare, missed string) {
				parent := filepath.Dir(dir)
				renameTo(t, parent, parent+".away")
				renameTo(t, spare, filepath.Join(parent+".away", filepath.Base(dir), filepath.Base(missed)))
				requireReported(t, w, clk, dir)
				renameTo(t, parent+".away", parent)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tempDir(t)
			dir := filepath.Join(root, "claude", "sessions")
			recordsIn(t, dir, "1.json")
			spare, missed := filepath.Join(root, "spare"), filepath.Join(dir, "2.json")
			rewrite(t, spare, "{}")
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))

			c.miss(t, w, clk, dir, spare, missed)
			if rep := w.Verify(); rep.Held != 1 || rep.Armed != 0 || len(rep.Failed) != 0 {
				t.Fatalf("Verify: %+v; want the same directory held and nothing wrong", rep)
			}
			flushIfAny(t, w, clk, base.Add(DefaultWindow)) // the file may be reported now that it was found

			rewrite(t, missed, "{}") // nothing else in the directory changes
			requireReported(t, w, clk, missed)
		})
	}
}

// WRONG: a directory that can be listed but not searched losing the watch on its
// files without a word. Nobody can say what its names are then, and nothing
// tells the watcher that the permission is back.
func TestADirectoryThatCannotBeSearchedIsNotSilent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search every directory")
	}
	chmod := func(t *testing.T, dir string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	unsearchable := func(t *testing.T, dir string) {
		t.Helper()
		chmod(t, dir, 0o600)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}

	t.Run("at Arm", func(t *testing.T) {
		dir := filepath.Join(tempDir(t), "sessions")
		one := recordsIn(t, dir, "1.json")[1]
		w, clk := start(t, roomy)
		unsearchable(t, dir)
		if rep := w.Arm([]model.WatchTarget{spine(dir)}); rep.Armed != 0 || len(rep.Failed) != 1 {
			t.Errorf("Arm: %+v; want it to fail", rep)
		}
		chmod(t, dir, 0o700)
		mustArm(t, w, spine(dir))
		flushIfAny(t, w, clk, base.Add(DefaultWindow))
		rewrite(t, one, "{}")
		requireReported(t, w, clk, one)
	})

	t.Run("at a rescan", func(t *testing.T) {
		root := tempDir(t)
		dir, elsewhere := filepath.Join(root, "sessions"), filepath.Join(root, "real.json")
		one, link := recordsIn(t, dir, "1.json")[1], filepath.Join(dir, "link.json")
		rewrite(t, elsewhere, "{}")
		symlinkTo(t, elsewhere, link)
		w, clk := start(t, roomy)
		mustArm(t, w, spine(dir))
		unsearchable(t, dir)
		requireReported(t, w, clk, dir)

		// No name in dir can change now. The file behind the link can.
		if err := os.Remove(elsewhere); err != nil {
			t.Fatal(err)
		}
		flush(t, clk, base.Add(DefaultWindow))
		if ev := <-w.Events(); !errors.Is(ev.Err, fs.ErrPermission) {
			t.Errorf("the first Event is %+v, want the failed listing", ev)
		} else {
			nextEvent(t, w) // the link itself
		}

		chmod(t, dir, 0o700)
		requireReported(t, w, clk, dir)
		if rep := w.Verify(); rep.Held != 1 || len(rep.Failed) != 0 {
			t.Fatalf("Verify: %+v; want the directory held and nothing wrong", rep)
		}
		flushIfAny(t, w, clk, base.Add(DefaultWindow))
		rewrite(t, one, "{}")
		requireReported(t, w, clk, one)
	})
}

// A link that leads nowhere is not a fault of the directory it is in.
func TestLinksThatLeadNowhereDoNotFailTheArm(t *testing.T) {
	dir := filepath.Join(tempDir(t), "sessions")
	one := recordsIn(t, dir, "1.json")[1]
	symlinkTo(t, filepath.Join(dir, "absent"), filepath.Join(dir, "dangling"))
	symlinkTo(t, filepath.Join(dir, "loop"), filepath.Join(dir, "loop"))
	symlinkTo(t, filepath.Join(one, "x"), filepath.Join(dir, "through-a-file"))
	symlinkTo(t, strings.Repeat("x", 300), filepath.Join(dir, "too-long"))
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	rewrite(t, one, "{}")
	requireReported(t, w, clk, one)
}

// WRONG: a case-only rename leaving a descriptor under the old spelling. The
// old name still finds the file on a volume that ignores case.
func TestACaseOnlyRenameKeepsOneDescriptor(t *testing.T) {
	dir := filepath.Join(tempDir(t), "sessions")
	lower, upper := recordsIn(t, dir, "a.json")[1], filepath.Join(dir, "A.json")
	if _, err := os.Stat(upper); err != nil {
		t.Skipf("this volume tells the two spellings apart: %v", err)
	}
	files := identify(t, lower)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	renameTo(t, lower, upper)
	requireReported(t, w, clk, lower, upper)
	requireDescriptors(t, "after the rename", files, 1)
	rewrite(t, upper, "{}")
	requireReported(t, w, clk, upper)
}

// --- an owner that is held up -----------------------------------------------

// holdOwner makes the backend's owner wait, as a file system that does not
// answer would. It ends with the test.
func holdOwner(t *testing.T, w *Watcher) {
	t.Helper()
	reply := make(chan error) // no room, so the owner waits for a reader
	w.fsw.cmds <- command{path: "/x", remove: true, reply: reply}
	w.fsw.wake()
	within(t, "the owner's wait", func() {
		for len(w.fsw.cmds) > 0 {
			time.Sleep(time.Millisecond)
		}
	})
	t.Cleanup(func() { <-reply })
}

// WRONG: a Verify that needs the owner although nothing has to be listed again.
func TestVerifyDoesNotWaitForTheOwnerWhenNothingIsStale(t *testing.T) {
	dir := tempDir(t)
	w, _ := start(t, roomy)
	mustArm(t, w, spine(dir))
	holdOwner(t, w)
	within(t, "Verify", func() {
		if rep := w.Verify(); rep.Held != 1 || len(rep.Failed) != 0 {
			t.Errorf("Verify: %+v", rep)
		}
	})
}

// WRONG: a Release that waits for the owner after Stop has given up on it.
func TestReleaseReturnsAfterAStopThatGaveUp(t *testing.T) {
	kept, other := tempDir(t), tempDir(t)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(kept), spine(other))
	holdOwner(t, w)
	stopped := make(chan struct{})
	go func() { defer close(stopped); w.Stop() }()
	nextTimer(t, clk).Fire(base.Add(closeDrainWait))
	within(t, "Stop", func() { <-stopped })
	within(t, "Release", func() {
		rep := w.Release([]model.WatchTarget{spine(kept)})
		if rep.Released != 2 || rep.Held != 0 || rep.Cost != 0 || !slices.Contains(rep.Degraded, DegradedUnavailable) {
			t.Errorf("Release: %+v; want nothing held and the watcher unavailable", rep)
		}
	})
}

// requireOutOfDescriptors takes the Event that says a directory could not be
// listed for want of descriptors.
func requireOutOfDescriptors(t *testing.T, w *Watcher) {
	t.Helper()
	select {
	case ev := <-w.Events():
		if !errors.Is(ev.Err, syscall.EMFILE) {
			t.Fatalf("the Event is %+v, want EMFILE", ev)
		}
	case <-time.After(eventWait):
		t.Fatal("nothing said that the directory could not be read")
	}
}

// WRONG: a second attempt that fails sending an Event. An Event starts a new
// cycle, that cycle calls Verify, and Verify tries again, for ever.
func TestARetryThatKeepsFailingIsInTheReportAndSendsNothing(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "sessions"))
	spare := filepath.Join(root, "spare")
	rewrite(t, spare, "{}")
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))

	restore := leaveDescriptors(t, 0)
	renameTo(t, spare, filepath.Join(dir, "1.json"))
	requireOutOfDescriptors(t, w)
	for i := range 3 {
		rep := w.Verify()
		if len(rep.Failed) != 1 || rep.Failed[0].Kind != model.ProblemWatchLimit || rep.Failed[0].Path != dir {
			t.Fatalf("Verify %d: %+v; want one watch-limit problem for %s", i, rep, dir)
		}
		if err := noTimerWithin(clk, quietWait); err != nil {
			t.Fatalf("Verify %d: %v", i, err)
		}
		if ev, ok := noEventWithin(w, 0); ok {
			t.Fatalf("Verify %d sent %+v", i, ev)
		}
	}
	restore()
	if rep := w.Verify(); len(rep.Failed) != 0 {
		t.Fatalf("Verify with descriptors to spare: %+v", rep)
	}
}

// --- the owner, one step at a time ------------------------------------------

// testOwner is an owner with no goroutine: the test calls its steps.
func testOwner(t *testing.T) *owner {
	t.Helper()
	kq, err := syscall.Kqueue()
	if err != nil {
		t.Fatal(err)
	}
	o := newOwner(&backend{stale: make(chan struct{}, 1)}, kq)
	t.Cleanup(func() {
		for path := range o.targets {
			o.release(path)
		}
		syscall.Close(kq)
	})
	return o
}

func vnodeEvent(fd int, changes uint32) syscall.Kevent_t {
	var ev syscall.Kevent_t
	syscall.SetKevent(&ev, fd, syscall.EVFILT_VNODE, 0)
	ev.Fflags = changes
	return ev
}

// requireTrueMap fails unless every number the owner holds is open on what its
// path names.
func requireTrueMap(t *testing.T, o *owner) {
	t.Helper()
	for fd, w := range o.open {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			t.Fatalf("descriptor %d for %s: %v", fd, w.path, err)
		}
		if got, want := (fileID{dev: st.Dev, ino: st.Ino}), identify(t, w.path)[0].id; got != want {
			t.Fatalf("descriptor %d is open on %v, and %s is %v", fd, got, w.path, want)
		}
	}
}

func TestABatchThatNamesAReusedOrAStrayNumber(t *testing.T) {
	root := tempDir(t)
	dir := filepath.Join(root, "sessions")
	recordsIn(t, dir, "1.json", "2.json")
	spare := filepath.Join(root, "spare")
	rewrite(t, spare, "{}")
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	stray, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer stray.Close()

	one, three := filepath.Join(dir, "1.json"), filepath.Join(dir, "3.json")
	dirFD, oneFD := o.targets[dir].self.fd, o.targets[dir].entries["1.json"].fd
	renameTo(t, spare, one)
	rewrite(t, three, "{}")
	was := len(o.open)
	batch := []syscall.Kevent_t{
		vnodeEvent(dirFD, syscall.NOTE_WRITE),
		vnodeEvent(oneFD, syscall.NOTE_DELETE),
		vnodeEvent(int(stray.Fd()), syscall.NOTE_DELETE),
		vnodeEvent(0, syscall.NOTE_WRITE),
		vnodeEvent(1<<20, syscall.NOTE_DELETE),
	}
	o.collect(batch)

	if !slices.Equal(o.names, []string{one, three}) {
		t.Fatalf("reported %v, want %v", o.names, []string{one, three})
	}
	if len(o.errs) != 0 {
		t.Fatalf("errors: %v", o.errs)
	}
	if len(o.open) != was+1 {
		t.Fatalf("%d descriptors before the batch and %d after; only the new file adds one", was, len(o.open))
	}
	if w := o.open[oneFD]; w == nil || w.path != three {
		t.Fatalf("number %d was not used again for %s, so this test proves nothing", oneFD, three)
	}
	requireTrueMap(t, o)

	// A path waits for the consumer once, however often it changes.
	o.collect(batch[1:2])
	o.collect(batch[1:2])
	if !slices.Equal(o.names, []string{one, three}) {
		t.Fatalf("the queue grew to %v", o.names)
	}
}

func TestAnEntryBeyondTheLimitIsReportedAndOpenedLater(t *testing.T) {
	dir := tempDir(t)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	paths := recordsIn(t, dir, "1.json", "2.json", "3.json")[1:]

	restore := leaveDescriptors(t, 2) // the listing takes both and gives them back
	o.rescan(o.targets[dir])
	restore()
	if !slices.Equal(o.names, paths) {
		t.Errorf("reported %v, want every new file", o.names)
	}
	if len(o.errs) != 1 || !errors.Is(o.errs[0], syscall.EMFILE) {
		t.Fatalf("errors %v, want one EMFILE", o.errs)
	}

	o.names, o.errs, o.queued = nil, nil, map[string]bool{}
	o.rescan(o.targets[dir])
	if !slices.Equal(o.names, paths[2:]) || len(o.errs) != 0 {
		t.Fatalf("the next rescan reported %v and errors %v, want %v opened", o.names, o.errs, paths[2:])
	}
	requireTrueMap(t, o)
}

// The listing decides which names there are. A name that comes back after the
// listing is dropped by that scan, and the directory's next event brings it in.
func TestANameThatComesBackAfterTheListingIsFoundByTheNextEvent(t *testing.T) {
	dir := tempDir(t)
	two := recordsIn(t, dir, "1.json", "2.json")[2]
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	next := func() []syscall.Kevent_t {
		t.Helper()
		buf := make([]syscall.Kevent_t, batchSize)
		limit := syscall.NsecToTimespec(eventWait.Nanoseconds())
		n, err := syscall.Kevent(o.kq, nil, buf, &limit)
		if err != nil || n == 0 {
			t.Fatalf("%d events, error %v", n, err)
		}
		return buf[:n]
	}
	if err := os.Remove(two); err != nil {
		t.Fatal(err)
	}
	next()                                                   // the removal is read; only what follows is new
	o.stat = func(p string) (identity, fs.FileInfo, error) { // the first stat comes after the listing
		o.stat = identityOf
		rewrite(t, two, "{}")
		return identityOf(p)
	}
	o.rescan(o.targets[dir])
	if o.targets[dir].entries["2.json"] != nil {
		t.Fatal("the scan kept a name that was not listed, so this test proves nothing")
	}
	o.names, o.queued = nil, map[string]bool{}
	o.collect(next())
	if !slices.Equal(o.names, []string{two}) || o.targets[dir].entries["2.json"].fd == noFD {
		t.Fatalf("the next event reported %v, want %s watched again", o.names, two)
	}
	requireTrueMap(t, o)
}

// A stat that fails for a passing reason says nothing about the file. Its
// descriptor stays, and the target is listed again.
func TestAPassingStatErrorKeepsTheDescriptor(t *testing.T) {
	dir := tempDir(t)
	one := recordsIn(t, dir, "1.json")[1]
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	tg := o.targets[dir]
	fd := tg.entries["1.json"].fd
	o.stat = func(path string) (identity, fs.FileInfo, error) {
		return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EIO}
	}
	o.rescan(tg)
	if got := tg.entries["1.json"].fd; got != fd {
		t.Errorf("the descriptor on %s was %d and is %d", one, fd, got)
	}
	if len(o.errs) != 1 || !errors.Is(o.errs[0], syscall.EIO) || len(o.names) != 0 || !tg.stale {
		t.Errorf("errors %v, reported %v, stale %v; want one EIO and a stale target", o.errs, o.names, tg.stale)
	}
	o.stat = identityOf
	if failed := o.retry(); len(failed) != 0 || len(o.names) != 0 || tg.stale {
		t.Errorf("the retry returned %v and reported %v, stale %v", failed, o.names, tg.stale)
	}
	requireTrueMap(t, o)
}

// A file can be rewritten after a read and before the retry that finds it, so a
// retry that succeeds reports the directory, once. One that fails reports
// nothing. And only a target that needs it is listed again.
func TestARetryReportsTheDirectoryOnceItSucceeds(t *testing.T) {
	dir := tempDir(t)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	paths := recordsIn(t, dir, "1.json", "2.json", "3.json")[1:]
	if failed := o.retry(); len(failed) != 0 || len(o.open) != 1 {
		t.Fatalf("a retry with nothing to make up for listed the directory: %v, %d open", failed, len(o.open))
	}

	restore := leaveDescriptors(t, 2) // two of the three files
	o.rescan(o.targets[dir])
	restore()
	if !slices.Equal(o.names, paths) || len(o.errs) != 1 {
		t.Fatalf("the rescan reported %v and errors %v", o.names, o.errs)
	}
	o.names, o.errs, o.queued = nil, nil, map[string]bool{}

	recordsIn(t, dir, "4.json", "5.json")
	restore = leaveDescriptors(t, 2) // the third file and one of these
	failed := o.retry()
	restore()
	if len(failed) != 1 || failed[0].path != dir || !errors.Is(failed[0].err, syscall.EMFILE) {
		t.Fatalf("the retry returned %v, want EMFILE for %s", failed, dir)
	}
	if len(o.names) != 0 || len(o.errs) != 0 {
		t.Fatalf("a failed retry sent %v and %v", o.names, o.errs)
	}

	if failed := o.retry(); len(failed) != 0 || len(o.errs) != 0 {
		t.Fatalf("the last retry failed: %v, errors %v", failed, o.errs)
	}
	if !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("the last retry reported %v, want only %s", o.names, dir)
	}
	if len(o.open) != 6 {
		t.Fatalf("%d descriptors are open, want the directory and its five files", len(o.open))
	}
	requireTrueMap(t, o)
	if o.names = nil; len(o.retry()) != 0 || len(o.names) != 0 {
		t.Fatalf("a retry after a full listing reported %v", o.names)
	}
}

// A retry that fails can open a file and must not say so. The next full
// listing says it, even when it is a rescan that finds nothing new. And a retry
// that finds nothing missing has nothing to say.
func TestWhatAFailedRetryFoundIsReportedByTheNextFullListing(t *testing.T) {
	dir := tempDir(t)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	tg := o.targets[dir]
	restore := leaveDescriptors(t, 0)
	o.rescan(tg)
	restore()
	if len(o.errs) != 1 {
		t.Fatalf("the rescan reported errors %v, want one", o.errs)
	}
	if failed := o.retry(); len(failed) != 0 || len(o.names) != 0 {
		t.Fatalf("a retry that found nothing missing returned %v and reported %v", failed, o.names)
	}

	restore = leaveDescriptors(t, 0)
	o.rescan(tg)
	restore()
	paths := recordsIn(t, dir, "1.json", "2.json", "3.json")[1:]
	restore = leaveDescriptors(t, 2)
	failed := o.retry()
	restore()
	if len(failed) != 1 || len(o.names) != 0 {
		t.Fatalf("a retry without room for every file returned %v and reported %v", failed, o.names)
	}
	if err := os.Remove(paths[2]); err != nil { // the file that had no descriptor
		t.Fatal(err)
	}
	o.rescan(tg)
	if !slices.Contains(o.names, dir) {
		t.Fatalf("the next rescan reported %v, want %s among them", o.names, dir)
	}
	requireTrueMap(t, o)
}

// --- how it ends --------------------------------------------------------------

func TestTheBackendServesAndClosesWithNobodyReading(t *testing.T) {
	root := tempDir(t)
	dir, other := filepath.Join(root, "a"), filepath.Join(root, "b")
	files := identify(t, append(recordsIn(t, dir, "1.json"), recordsIn(t, other, "1.json")...)...)
	b, err := newBackend()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Add(dir); err != nil {
		t.Fatal(err)
	}
	rewrite(t, filepath.Join(dir, "1.json"), "{}")
	rewrite(t, filepath.Join(dir, "2.json"), "{}")
	time.Sleep(settle) // the owner is now waiting for somebody to take the first event

	within(t, "Add and Remove", func() {
		if err := b.Add(other); err != nil {
			t.Error(err)
		}
		if err := b.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	within(t, "Close", func() { b.Close() })
	requireDescriptors(t, "after Close", files, 0)
	if _, ok := <-b.Events; ok {
		t.Error("Events is open after Close")
	}
}

func TestCloseIsSafeTwiceAndFromSeveralGoroutines(t *testing.T) {
	b, err := newBackend()
	if err != nil {
		t.Fatal(err)
	}
	within(t, "Close", func() {
		done := make(chan struct{})
		for range 4 {
			go func() { b.Close(); done <- struct{}{} }()
		}
		for range 4 {
			<-done
		}
		b.Close()
	})
	for _, err := range []error{b.Add(tempDir(t)), b.Remove("/x")} {
		if !errors.Is(err, errClosed) {
			t.Errorf("a command after Close: %v, want %v", err, errClosed)
		}
	}
}

func TestAnArmThatRacesStopReturns(t *testing.T) {
	dir := filepath.Join(tempDir(t), "sessions")
	files := identify(t, recordsIn(t, dir, "1.json", "2.json")...)
	for range 10 {
		w, _ := start(t, roomy)
		started, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			close(started)
			for !w.Stopped() {
				w.Arm([]model.WatchTarget{spine(dir)})
				w.Release(nil)
			}
		}()
		<-started
		within(t, "Stop", w.Stop)
		within(t, "Arm", func() { <-done })
		requireDescriptors(t, "after Stop", files, 0)
	}
}

// An owner that cannot read its kqueue says so and ends, and no caller is left
// waiting for it. The descriptor here is no kqueue, so every read of it fails.
func TestAnOwnerThatCannotReadReportsAndEnds(t *testing.T) {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := serve(fd)
	select {
	case err := <-b.Errors:
		if err == nil {
			t.Error("a nil error")
		}
	case <-time.After(eventWait):
		t.Fatal("the failure was not reported")
	}
	within(t, "the backend", func() {
		if _, ok := <-b.Events; ok {
			t.Error("an event from a kqueue that cannot be read")
		}
		if err := b.Add(tempDir(t)); !errors.Is(err, errClosed) {
			t.Errorf("Add: %v, want %v", err, errClosed)
		}
		if err := b.Remove("/x"); !errors.Is(err, errClosed) {
			t.Errorf("Remove: %v, want %v", err, errClosed)
		}
		b.Close()
	})
}

// The watcher tells its owner that its backend ended, and then holds nothing.
func TestAWatcherWhoseBackendEndsSaysSoAndStops(t *testing.T) {
	dir := tempDir(t)
	w, _ := start(t, roomy)
	mustArm(t, w, spine(dir))
	w.fsw.Close()
	within(t, "the watcher", func() {
		if ev := <-w.Events(); ev.Err == nil {
			t.Errorf("the first Event is %+v, want an error", ev)
		}
		if _, ok := <-w.Events(); ok {
			t.Error("Events is open after the backend ended")
		}
		w.Stop()
	})
	if w.Holds(dir) {
		t.Error("a stopped watcher holds a target")
	}
}
