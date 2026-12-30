package watch

// What the darwin backend must do beyond closing its descriptors: follow a
// path to the object it names now, and end in every state it can be in.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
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

// listAgain makes a new file in dir and waits until it is reported, so dir has
// been listed after everything the test did before. It takes what else was
// reported by then.
func listAgain(t *testing.T, w *Watcher, clk *ports.FakeClock, dir string) {
	t.Helper()
	next := filepath.Join(dir, "next.json")
	rewrite(t, next, "{}")
	for !slices.Contains(reported(t, w, clk), next) {
	}
	flushIfAny(t, w, clk, base.Add(DefaultWindow))
}

// requireVerify runs Verify over one held target, and waits until the owner has
// done what Verify asked of it. It fails unless nothing is wrong with the target
// and the next window names exactly want. With no want, nothing may be reported.
func requireVerify(t *testing.T, w *Watcher, clk *ports.FakeClock, want ...string) {
	t.Helper()
	if rep := w.Verify(); rep.Held != 1 || rep.Armed != 0 || len(rep.Failed) != 0 {
		t.Fatalf("Verify: %+v; want the same target held and nothing wrong", rep)
	}
	// When the owner has taken the request and then serves a command, the look has
	// started. It has dealt with the answer when nothing looks any more.
	within(t, "the owner", func() {
		for len(w.fsw.asked) > 0 {
			time.Sleep(time.Millisecond)
		}
		if err := w.fsw.Remove("/not-a-target"); err != nil {
			t.Error(err)
		}
		for len(w.fsw.looking) > 0 {
			time.Sleep(time.Millisecond)
		}
	})
	if len(want) > 0 {
		requireReported(t, w, clk, want...)
		return
	}
	if err := noTimerWithin(clk, quietWait); err != nil {
		t.Fatalf("Verify with nothing to find: %v", err)
	}
	if ev, ok := noEventWithin(w, 0); ok {
		t.Fatalf("Verify with nothing to find sent %+v", ev)
	}
}

// WRONG: a link giving up its file because the path did not lead there for a
// while. The file is the same one when it comes back, nothing in the armed
// directory changes, and every later rewrite is silent.
func TestALinkWhoseTargetWasOutOfReachIsStillWatched(t *testing.T) {
	for _, c := range []struct {
		name       string
		away, back func(t *testing.T, folder, file string)
	}{
		{
			name: "its folder lost the search permission",
			away: func(t *testing.T, folder, _ string) {
				if os.Geteuid() == 0 {
					t.Skip("root can search every directory")
				}
				t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
				if err := os.Chmod(folder, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			back: func(t *testing.T, folder, _ string) {
				if err := os.Chmod(folder, 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "its folder was renamed away",
			away: func(t *testing.T, folder, _ string) { renameTo(t, folder, folder+".away") },
			back: func(t *testing.T, folder, _ string) { renameTo(t, folder+".away", folder) },
		},
		{
			name: "it was renamed away itself",
			away: func(t *testing.T, _, file string) { renameTo(t, file, file+".away") },
			back: func(t *testing.T, _, file string) { renameTo(t, file+".away", file) },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tempDir(t)
			dir, folder := mkdir(t, filepath.Join(root, "sessions")), filepath.Join(root, "elsewhere")
			file, link := recordsIn(t, folder, "real.json")[1], filepath.Join(dir, "link.json")
			symlinkTo(t, file, link)
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))
			rewrite(t, file, "{}")
			requireReported(t, w, clk, link)

			c.away(t, folder, file)
			if _, err := os.Stat(link); err == nil {
				t.Fatal("the link still leads to its file, so this test proves nothing")
			}
			listAgain(t, w, clk, dir)
			c.back(t, folder, file)
			flushIfAny(t, w, clk, base.Add(DefaultWindow)) // the return may be reported

			rewrite(t, file, "{}")
			requireReported(t, w, clk, link)
		})
	}
}

// WRONG: a link staying without a watch after its file was deleted and another
// one took the path. The armed directory does not change then, so only Verify
// can find the new file. It may have been written before it was found, so the
// directory is reported, once.
func TestALinkIsWatchedAgainWhenAnotherFileTakesItsTargetsPlace(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "sessions"))
	file, link := recordsIn(t, filepath.Join(root, "elsewhere"), "real.json")[1], filepath.Join(dir, "link.json")
	symlinkTo(t, file, link)
	old := identify(t, file)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	requireDescriptors(t, "while armed", old, 1)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	listAgain(t, w, clk, dir)
	requireDescriptors(t, "after the file was deleted", old, 0)
	rewrite(t, file, "{}")
	now := identify(t, file)
	if now[0].id == old[0].id {
		t.Skip("this volume gave the new file the old one's number, so the two cannot be told apart")
	}

	requireVerify(t, w, clk, dir)
	requireDescriptors(t, "after Verify, on the deleted file", old, 0)
	requireDescriptors(t, "after Verify, on the new file", now, 1)
	requireVerify(t, w, clk)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// WRONG: a link that led nowhere when its directory was armed staying without a
// watch once its file exists.
func TestALinkThatLedNowhereWhenArmedIsWatchedOnceItsTargetExists(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "sessions"))
	file, link := filepath.Join(root, "real.json"), filepath.Join(dir, "link.json")
	symlinkTo(t, file, link)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))

	rewrite(t, file, "{}")
	requireVerify(t, w, clk, dir)
	requireDescriptors(t, "after Verify", identify(t, file), 1)
	requireVerify(t, w, clk)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// linkOut makes a directory to arm, with a link in it to a file elsewhere.
func linkOut(t *testing.T) (dir, link, file string) {
	t.Helper()
	root := tempDir(t)
	dir, file = mkdir(t, filepath.Join(root, "sessions")), filepath.Join(root, "elsewhere", "real.json")
	recordsIn(t, filepath.Dir(file), "real.json")
	link = filepath.Join(dir, "link.json")
	symlinkTo(t, file, link)
	return dir, link, file
}

// WRONG: a descriptor that stays open on something that was deleted, which keeps
// its space on the disk. And one given up while the file is still there under
// another name.
func TestALinkThatLeadsNowhereKeepsOnlyAFileThatHasAName(t *testing.T) {
	for _, c := range []struct {
		name string
		// gone takes the target's name away. other is a free path beside it.
		gone func(t *testing.T, target, other string)
		want int
	}{
		{
			name: "a deleted file",
			gone: func(t *testing.T, target, _ string) {
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "a file that has another name left",
			gone: func(t *testing.T, target, other string) {
				if err := os.Link(target, other); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
			},
			want: 1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _, target := linkOut(t)
			object := identify(t, target)
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))
			requireDescriptors(t, "while armed", object, 1)

			c.gone(t, target, target+".other")
			listAgain(t, w, clk, dir)
			requireDescriptors(t, "after the directory was listed again", object, c.want)
			requireVerify(t, w, clk)
			requireDescriptors(t, "after Verify", object, c.want)
		})
	}
}

// WRONG: a link whose own file is back not being reported. Its folder comes back
// without an event, and what was read meanwhile was read without the file. The
// report comes once, and after it Verify asks nothing more of the owner.
func TestVerifyReportsOnceThatALinkLeadsToItsFileAgain(t *testing.T) {
	dir, link, file := linkOut(t)
	folder, object := filepath.Dir(file), identify(t, file)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	renameTo(t, folder, folder+".away")
	listAgain(t, w, clk, dir)
	renameTo(t, folder+".away", folder)

	requireVerify(t, w, clk, dir)
	requireDescriptors(t, "after Verify", object, 1)
	requireVerify(t, w, clk)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
	other := filepath.Join(dir, "other.json")
	rewrite(t, other, "{}") // the link is looked at again
	requireReported(t, w, clk, other)

	holdOwner(t, w)
	within(t, "Verify with no lost link", func() { w.Verify() })
	if n := len(w.fsw.cmds) + len(w.fsw.asked); n != 0 {
		t.Errorf("Verify with no lost link asked the owner for %d things", n)
	}
}

// WRONG: a link that takes an ordinary file's name keeping that file's
// descriptor. The link never led to it, and the file's writes are then reported
// under the link's name.
func TestADeadLinkInPlaceOfAFileDoesNotKeepTheFile(t *testing.T) {
	root := tempDir(t)
	dir := filepath.Join(root, "sessions")
	one, elsewhere := recordsIn(t, dir, "1.json")[1], filepath.Join(root, "elsewhere")
	if err := os.Link(one, elsewhere); err != nil {
		t.Fatal(err)
	}
	object := identify(t, one)
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	requireDescriptors(t, "while armed", object, 1)

	dead := filepath.Join(root, "dead")
	symlinkTo(t, filepath.Join(root, "absent"), dead)
	renameTo(t, dead, one)
	requireReported(t, w, clk, one)
	requireDescriptors(t, "after the link took its name", object, 0)
	rewrite(t, elsewhere, "{}")
	if err := noTimerWithin(clk, quietWait); err != nil {
		t.Fatalf("a write to the file the link never led to: %v", err)
	}
}

// WRONG: a file that was moved out and linked back in one step still counting as
// an ordinary one. It is the same file, so its descriptor stays, and the link
// must keep it like any other link.
func TestAFileMovedOutAndLinkedBackIsKeptAsALink(t *testing.T) {
	root := tempDir(t)
	dir, folder := filepath.Join(root, "sessions"), mkdir(t, filepath.Join(root, "elsewhere"))
	one, real := recordsIn(t, dir, "1.json")[1], filepath.Join(folder, "real.json")
	if err := os.Link(one, real); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	link := filepath.Join(root, "link")
	symlinkTo(t, real, link)
	renameTo(t, link, one)
	listAgain(t, w, clk, dir)

	renameTo(t, folder, folder+".away")
	other := filepath.Join(dir, "other.json")
	rewrite(t, other, "{}")
	requireReported(t, w, clk, one, other)
	renameTo(t, folder+".away", folder)
	rewrite(t, real, "{}")
	requireReported(t, w, clk, one)
}

// WRONG: a link that Verify found being taken for an ordinary file, and losing its
// file the next time the path does not lead there.
func TestALinkThatVerifyFoundIsKeptTheNextTime(t *testing.T) {
	dir, link, file := linkOut(t)
	folder := filepath.Dir(file)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	rewrite(t, file, "{}")
	requireVerify(t, w, clk, dir)

	renameTo(t, folder, folder+".away")
	listAgain(t, w, clk, dir)
	renameTo(t, folder+".away", folder)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// freeNumber returns a descriptor number that nothing in this process has open,
// not even one it was started with. New descriptors get the lowest free number, so
// they do not reach it.
func freeNumber() int {
	n := 200
	for {
		var st syscall.Stat_t
		if syscall.Fstat(n, &st) == syscall.EBADF {
			return n
		}
		n++
	}
}

// WRONG: a link that comes back while another entry of its directory keeps
// failing being watched and never reported. And a failure that lasts being
// reported again and again: each report starts a cycle, which calls Verify.
func TestALinkThatComesBackBesideALastingFailureIsReportedOnce(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	// A stat of a number that nothing has open fails with EBADF, which says nothing
	// about the link.
	symlinkTo(t, fmt.Sprintf("/dev/fd/%d", freeNumber()), filepath.Join(dir, "failing"))
	select {
	case ev := <-w.Events():
		if !errors.Is(ev.Err, syscall.EBADF) {
			t.Fatalf("the Event is %+v, want EBADF", ev)
		}
	case <-time.After(eventWait):
		t.Fatal("nothing said that an entry failed")
	}
	verify := func() {
		t.Helper()
		if rep := w.Verify(); rep.Held != 1 || len(rep.Failed) != 1 || rep.Failed[0].Path != dir {
			t.Fatalf("Verify: %+v; want %s held and in Failed", rep, dir)
		}
	}
	quiet := func() {
		t.Helper()
		if err := noTimerWithin(clk, quietWait); err != nil {
			t.Fatalf("Verify with nothing new to find: %v", err)
		}
		if ev, ok := noEventWithin(w, 0); ok {
			t.Fatalf("Verify with nothing new to find sent %+v", ev)
		}
	}
	verify()
	quiet()

	rewrite(t, file, "{}")
	verify()
	requireReported(t, w, clk, dir)
	for range 3 {
		verify()
		quiet()
	}
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// A pipe is never opened, so the link is not watched. But it leads somewhere now,
// and that is said once.
func TestVerifyReportsOnceThatALinkLeadsToAPipeNow(t *testing.T) {
	dir, _, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	fifoAt(t, file)
	requireVerify(t, w, clk, dir)
	requireDescriptors(t, "on the pipe", identify(t, file), 0)
	requireVerify(t, w, clk)
}

// WRONG: a link that leads nowhere being a problem, or being reported at every
// Verify. A report starts a cycle, and that cycle calls Verify again. And one
// that is forgotten after a few of them.
func TestALinkThatStillLeadsNowhereIsNoProblemAndIsNotForgotten(t *testing.T) {
	for _, c := range []struct {
		name string
		away func(t *testing.T, file string)
		want int // descriptors on the file while the link leads nowhere
	}{
		{
			name: "its file was deleted",
			away: func(t *testing.T, file string) {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "its file has another name now",
			away: func(t *testing.T, file string) { renameTo(t, file, file+".away") },
			want: 1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, link, file := linkOut(t)
			symlinkTo(t, filepath.Join(filepath.Dir(file), "absent"), filepath.Join(dir, "dangling"))
			old := identify(t, file)
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))
			c.away(t, file)
			listAgain(t, w, clk, dir)
			for range 3 {
				requireVerify(t, w, clk)
				requireDescriptors(t, "while the link leads nowhere", old, c.want)
			}

			rewrite(t, file, "{}")
			requireVerify(t, w, clk, dir)
			requireDescriptors(t, "on the file before", old, 0)
			rewrite(t, file, "{}")
			requireReported(t, w, clk, link)
		})
	}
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
// answer would, until release is called or the test ends.
func holdOwner(t *testing.T, w *Watcher) (release func()) {
	t.Helper()
	reply := make(chan error) // no room, so the owner waits for a reader
	w.fsw.cmds <- command{path: "/x", remove: true, reply: reply}
	w.fsw.wake()
	within(t, "the owner's wait", func() {
		for len(w.fsw.cmds) > 0 {
			time.Sleep(time.Millisecond)
		}
	})
	held := true
	release = func() {
		if held {
			held = false
			<-reply
		}
	}
	t.Cleanup(release)
	return release
}

// WRONG: a Verify that waits for the owner because of a link that leads nowhere.
// Such a link can stay like that for ever, and the owner can be waiting for a
// file system that does not answer.
func TestVerifyDoesNotWaitForTheOwnerToFollowALink(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	release := holdOwner(t, w)
	verify := func() {
		t.Helper()
		within(t, "Verify", func() {
			if rep := w.Verify(); rep.Held != 1 || len(rep.Failed) != 0 {
				t.Errorf("Verify: %+v; want the directory held and nothing wrong", rep)
			}
		})
	}
	for range 3 {
		verify()
	}
	if len(w.fsw.asked) != 1 || len(w.fsw.cmds) != 0 {
		t.Errorf("%d requests and %d commands wait for the owner after three calls, want one request", len(w.fsw.asked), len(w.fsw.cmds))
	}

	rewrite(t, file, "{}")
	release()
	requireReported(t, w, clk, dir)
	requireVerify(t, w, clk)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// holdLooks makes every stat of link wait, as a file system that does not answer
// would, from the call of hold until release is called or the test ends. began
// gets a value for each. It must come before the first target is armed.
func holdLooks(t *testing.T, w *Watcher, link string) (hold, release func(), began chan struct{}) {
	t.Helper()
	held, let := make(chan struct{}), make(chan struct{})
	began = make(chan struct{}, 100)
	w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
		if path == link {
			select {
			case <-held:
				began <- struct{}{}
				<-let
			default:
			}
		}
		return identityOf(path)
	}
	released := false
	release = func() {
		if !released {
			released = true
			close(let)
		}
	}
	t.Cleanup(release)
	return func() { close(held) }, release, began
}

// WRONG: a link into a file system that does not answer holding up the owner. The
// other watches are silent then, and an Arm or a Release waits as long as the file
// system does.
func TestALinkWhoseFileSystemDoesNotAnswerHoldsUpNothingElse(t *testing.T) {
	dir, link, file := linkOut(t)
	one := recordsIn(t, dir, "1.json")[1]
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	second, third := tempDir(t), tempDir(t)
	w, clk := start(t, roomy)
	hold, release, began := holdLooks(t, w, link)
	mustArm(t, w, spine(dir), spine(second))
	hold()
	verify := func(held int) {
		t.Helper()
		within(t, "Verify", func() {
			if rep := w.Verify(); rep.Held != held || len(rep.Failed) != 0 {
				t.Errorf("Verify: %+v; want %d held and nothing wrong", rep, held)
			}
		})
	}
	verify(2)
	within(t, "the look at the link", func() { <-began })

	rewrite(t, one, "{}")
	requireReported(t, w, clk, one)
	within(t, "Arm", func() { mustArm(t, w, spine(third)) })
	within(t, "Release", func() {
		if rep := w.Release([]model.WatchTarget{spine(dir), spine(third)}); rep.Released != 1 {
			t.Errorf("Release: %+v; want one released", rep)
		}
	})
	for range 3 {
		verify(2)
		within(t, "Arm", func() { mustArm(t, w, spine(second)) }) // the owner has served what Verify asked
		within(t, "Release", func() { w.Release([]model.WatchTarget{spine(dir), spine(third)}) })
	}
	if len(began) != 0 {
		t.Errorf("%d more looks at the link began while the first one waits", len(began))
	}
	within(t, "Release", func() { w.Release([]model.WatchTarget{spine(dir)}) })

	rewrite(t, file, "{}")
	release()
	requireReported(t, w, clk, dir)
	requireVerify(t, w, clk)
	requireDescriptors(t, "after the look", identify(t, file), 1)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// WRONG: a Verify during a look being forgotten. The look has passed the first
// link and waits for the second one, and by then the first one's file is there.
func TestAVerifyDuringALookLeadsToAnotherLook(t *testing.T) {
	root := tempDir(t)
	dir, folder := mkdir(t, filepath.Join(root, "sessions")), mkdir(t, filepath.Join(root, "elsewhere"))
	file, first, second := filepath.Join(folder, "real.json"), filepath.Join(dir, "1.json"), filepath.Join(dir, "2.json")
	symlinkTo(t, file, first)
	symlinkTo(t, filepath.Join(folder, "absent"), second)
	w, clk := start(t, roomy)
	hold, release, began := holdLooks(t, w, second)
	mustArm(t, w, spine(dir))
	hold()
	within(t, "Verify", func() { w.Verify() })
	within(t, "the look at the second link", func() { <-began })

	rewrite(t, file, "{}")
	within(t, "Verify", func() { w.Verify() })
	within(t, "the owner", func() { // it is awake, and has seen what there is to see
		if err := w.fsw.Remove("/not-a-target"); err != nil {
			t.Error(err)
		}
	})
	if len(began) != 0 {
		t.Error("another look began while the first one waits")
	}
	release()
	requireReported(t, w, clk, dir)
	if len(began) != 1 {
		t.Errorf("%d looks came after the first one, want one", len(began))
	}
	rewrite(t, file, "{}")
	requireReported(t, w, clk, first)
}

// WRONG: a Verify being forgotten because a command waits for the owner.
func TestAVerifyBesideAWaitingCommandLeadsToALook(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	release := holdOwner(t, w)
	w.fsw.cmds <- command{path: "/not-a-target", remove: true, reply: make(chan error, 1)}
	within(t, "Verify", func() { w.Verify() })
	rewrite(t, file, "{}")
	release()
	requireReported(t, w, clk, dir)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// WRONG: a link that leads nowhere for good being looked at again and again. Only
// Verify asks for a look.
func TestEachVerifyLeadsToOneLook(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	hold, release, began := holdLooks(t, w, link)
	mustArm(t, w, spine(dir))
	hold() // from here on each look is counted
	release()
	for i := range 3 {
		requireVerify(t, w, clk)
		if len(began) != i+1 {
			t.Fatalf("%d looks after %d calls of Verify", len(began), i+1)
		}
	}
}

// WRONG: a Stop that waits for a file system that does not answer. And a look that
// never ends after it, because nobody takes its answer.
func TestStopDoesNotWaitForALookAtALink(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	next := link + ".next" // the look comes to this one after the link
	symlinkTo(t, file, next)
	armed := identify(t, dir)
	w, _ := start(t, roomy)
	hold, release, began := holdLooks(t, w, link)
	held, looks := w.fsw.stat, make(chan struct{}, 100)
	w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
		if path == next {
			looks <- struct{}{}
		}
		return held(path)
	}
	mustArm(t, w, spine(dir))
	within(t, "the listing's look at the next link", func() { <-looks })
	hold()
	within(t, "Verify", func() { w.Verify() })
	within(t, "the look at the link", func() { <-began })
	within(t, "Stop", w.Stop)
	requireDescriptors(t, "after Stop", armed, 0)

	looking := func() bool {
		buf := make([]byte, 1<<20)
		return bytes.Contains(buf[:runtime.Stack(buf, true)], []byte(".(*backend).look"))
	}
	if !looking() {
		t.Fatal("no look waits any more, so this test proves nothing")
	}
	w.fsw.cmds <- command{} // there is no room for an answer
	release()
	within(t, "the end of the look", func() {
		for looking() {
			time.Sleep(time.Millisecond)
		}
	})
	if len(looks) != 0 {
		t.Error("a look went on to the next link after Stop")
	}
}

// statFails is what a stat of path returns when it fails with errno.
func statFails(path string, errno syscall.Errno) (identity, fs.FileInfo, error) {
	return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: errno}
}

// WRONG: an Arm that refuses a directory because of one entry. Nothing in it is
// watched then. And one that says nothing about that entry.
func TestAnEntryWhoseStatFailsDoesNotFailTheArm(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.EINVAL} { // no link, so EINVAL is no other case
		t.Run(errno.Error(), func(t *testing.T) {
			dir := tempDir(t)
			paths := recordsIn(t, dir, "1.json", "2.json", "3.json")
			w, clk := start(t, roomy)
			works := make(chan struct{})
			w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
				if path == paths[2] {
					select {
					case <-works:
					default:
						return statFails(path, errno)
					}
				}
				return identityOf(path)
			}
			if rep := mustArm(t, w, spine(dir)); rep.Armed != 1 || !w.Holds(dir) {
				t.Fatalf("Arm: %+v; want the directory armed", rep)
			}
			for _, other := range []string{paths[1], paths[3]} {
				rewrite(t, other, "{}")
				requireReported(t, w, clk, other)
			}
			for i := range 3 {
				rep := w.Verify()
				if rep.Held != 1 || len(rep.Failed) != 1 || rep.Failed[0].Path != dir || !contains(rep.Failed[0].Detail, paths[2]) {
					t.Fatalf("Verify %d: %+v; want %s held, and a problem that names %s", i, rep, dir, paths[2])
				}
				if err := noTimerWithin(clk, quietWait); err != nil {
					t.Fatalf("Verify %d: %v", i, err)
				}
			}

			close(works)
			requireVerify(t, w, clk, dir)
			requireVerify(t, w, clk)
			rewrite(t, paths[2], "{}")
			requireReported(t, w, clk, paths[2])
		})
	}
}

// WRONG: a directory being held that there are not enough descriptors for, because
// another entry had failed before.
func TestAnArmWithoutDescriptorsIsRefusedAlsoBesideAnotherFailure(t *testing.T) {
	dir := tempDir(t)
	paths := recordsIn(t, dir, "1.json", "2.json", "3.json", "4.json", "5.json", "6.json")
	files := identify(t, paths...)
	w, _ := start(t, roomy)
	w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
		if path == paths[1] {
			return statFails(path, syscall.EIO)
		}
		return identityOf(path)
	}
	restore := leaveDescriptors(t, 4) // the directory and three of its files
	rep := w.Arm([]model.WatchTarget{spine(dir)})
	restore()
	if rep.Armed != 0 || len(rep.Failed) != 1 || rep.Failed[0].Kind != model.ProblemWatchLimit {
		t.Fatalf("Arm: %+v; want one watch-limit problem and nothing armed", rep)
	}
	requireDescriptors(t, "after the failed Arm", files, 0)
}

// The same for each error that says so.
func TestAnAddWithoutDescriptorsKeepsNothing(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE} {
		dir := tempDir(t)
		recordsIn(t, dir, "1.json", "2.json")
		o := testOwner(t)
		o.b.stat = func(path string) (identity, fs.FileInfo, error) { return statFails(path, errno) }
		if err := o.add(dir); !errors.Is(err, errno) || len(o.targets)+len(o.open) != 0 {
			t.Errorf("add: %v, %d targets and %d descriptors; want %v and none", err, len(o.targets), len(o.open), errno)
		}
	}
}

// WRONG: a link being a problem because it changed while it was followed.
func TestALinkThatChangesWhileItIsFollowedIsNoProblem(t *testing.T) {
	dir, link, file := linkOut(t)
	one := recordsIn(t, dir, "1.json")[1]
	w, clk := start(t, roomy)
	w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
		if path == link {
			w.fsw.stat = identityOf
			return statFails(path, syscall.EINVAL)
		}
		return identityOf(path)
	}
	mustArm(t, w, spine(dir))
	rewrite(t, one, "{}")
	requireReported(t, w, clk, one)
	if len(w.fsw.stale) != 0 {
		t.Error("the directory has to be listed again because of the link")
	}
	requireVerify(t, w, clk, dir)
	requireVerify(t, w, clk)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
}

// WRONG: a link that leads to its file again and cannot be watched, without a
// word. The watcher's owner calls Verify when something is reported, and only
// Verify can say that the directory is not fully watched. And that being
// reported for as long as it lasts.
func TestALinkThatIsBackAndCannotBeWatchedIsReportedOnce(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	w, clk := start(t, roomy)
	mustArm(t, w, spine(dir))
	rewrite(t, file, "{}")
	restore := leaveDescriptors(t, 0)
	w.Verify()
	requireReported(t, w, clk, dir)
	for i := range 3 { // the first is the one that the report leads to
		rep := w.Verify()
		if rep.Held != 1 || len(rep.Failed) != 1 || rep.Failed[0].Kind != model.ProblemWatchLimit || rep.Failed[0].Path != dir {
			t.Fatalf("Verify %d: %+v; want one watch-limit problem for %s", i, rep, dir)
		}
		if err := noTimerWithin(clk, quietWait); err != nil {
			t.Fatalf("Verify %d: %v", i, err)
		}
	}
	restore()
	requireVerify(t, w, clk, dir)
	rewrite(t, file, "{}")
	requireReported(t, w, clk, link)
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
	b := &backend{
		cmds:    make(chan command, 1),
		stale:   make(chan struct{}, 1),
		lost:    make(chan struct{}, 1),
		asked:   make(chan struct{}, 1),
		looking: make(chan struct{}, 1),
		kq:      make(chan int, 1),
		done:    make(chan struct{}),
		stat:    identityOf,
	}
	b.kq <- kq
	o := newOwner(b, kq)
	t.Cleanup(func() {
		for path := range o.targets {
			o.release(path)
		}
		syscall.Close(<-b.kq)
		close(b.done)
	})
	return o
}

// nextBatch waits for the kernel's next events, as the owner's loop does.
func nextBatch(t *testing.T, o *owner) []syscall.Kevent_t {
	t.Helper()
	buf := make([]syscall.Kevent_t, batchSize)
	limit := syscall.NsecToTimespec(eventWait.Nanoseconds())
	n, err := syscall.Kevent(o.kq, nil, buf, &limit)
	if err != nil || n == 0 {
		t.Fatalf("%d events, error %v", n, err)
	}
	return buf[:n]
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
	if err := os.Remove(two); err != nil {
		t.Fatal(err)
	}
	nextBatch(t, o)                                            // the removal is read; only what follows is new
	o.b.stat = func(p string) (identity, fs.FileInfo, error) { // the first stat comes after the listing
		o.b.stat = identityOf
		rewrite(t, two, "{}")
		return identityOf(p)
	}
	o.rescan(o.targets[dir])
	if o.targets[dir].entries["2.json"] != nil {
		t.Fatal("the scan kept a name that was not listed, so this test proves nothing")
	}
	o.names, o.queued = nil, map[string]bool{}
	o.collect(nextBatch(t, o))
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
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EIO}
	}
	o.rescan(tg)
	if got := tg.entries["1.json"].fd; got != fd {
		t.Errorf("the descriptor on %s was %d and is %d", one, fd, got)
	}
	if len(o.errs) != 1 || !errors.Is(o.errs[0], syscall.EIO) || len(o.names) != 0 || !tg.stale {
		t.Errorf("errors %v, reported %v, stale %v; want one EIO and a stale target", o.errs, o.names, tg.stale)
	}
	o.b.stat = identityOf
	if failed := o.retry(); len(failed) != 0 || len(o.names) != 0 || tg.stale {
		t.Errorf("the retry returned %v and reported %v, stale %v", failed, o.names, tg.stale)
	}
	requireTrueMap(t, o)
}

// The same during a listing. The link keeps its file until a look succeeds, however
// often it fails in the same way.
func TestALinkThatChangesWhileItIsFollowedKeepsItsFile(t *testing.T) {
	dir, link, _ := linkOut(t)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	tg := o.targets[dir]
	fd := tg.entries[filepath.Base(link)].fd
	o.b.stat = func(path string) (identity, fs.FileInfo, error) { return statFails(path, syscall.EINVAL) }
	o.rescan(tg)
	if !slices.Equal(o.names, []string{link}) {
		t.Errorf("reported %v, want %s", o.names, link)
	}
	o.names, o.queued = nil, map[string]bool{}
	for range 3 {
		if e := tg.entries[filepath.Base(link)]; !e.lost || e.fd != fd || tg.stale || len(o.errs)+len(o.names) != 0 {
			t.Fatalf("the entry is %+v, stale %v, reported %v and %v; want a lost link with descriptor %d and nothing wrong", e, tg.stale, o.names, o.errs, fd)
		}
		followAgain(t, o)
	}
	o.b.stat = identityOf
	followAgain(t, o)
	if e := tg.entries[filepath.Base(link)]; e.lost || e.fd != fd || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("the entry is %+v and %v was reported, want descriptor %d and %s", e, o.names, fd, dir)
	}
	requireTrueMap(t, o)
}

// An ordinary file is not followed, so the same answer says that something is
// wrong with it.
func TestAnInvalidStatOfAnOrdinaryFileIsReportedAtAListing(t *testing.T) {
	dir := tempDir(t)
	recordsIn(t, dir, "1.json")
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	o.b.stat = func(path string) (identity, fs.FileInfo, error) { return statFails(path, syscall.EINVAL) }
	o.rescan(o.targets[dir])
	if len(o.errs) != 1 || !errors.Is(o.errs[0], syscall.EINVAL) || !o.targets[dir].stale {
		t.Errorf("errors %v, stale %v; want one EINVAL and a stale directory", o.errs, o.targets[dir].stale)
	}
	requireTrueMap(t, o)
}

// WRONG: a file staying without a watch because its name was a link's when the
// owner followed it. The directory was registered before that, whoever asked for
// the look, so its own event brings a listing that finds the file.
func TestAFileThatTakesALinksNameWhileItIsFollowedIsWatched(t *testing.T) {
	add := func(t *testing.T, o *owner, dir string) {
		t.Helper()
		if err := o.add(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		look func(t *testing.T, o *owner, dir, file string, swap func()) // the next stat after swap meets the change
	}{
		{
			name: "during an Add",
			look: func(t *testing.T, o *owner, dir, _ string, swap func()) {
				swap()
				add(t, o, dir)
			},
		},
		{
			name: "during a listing",
			look: func(t *testing.T, o *owner, dir, _ string, swap func()) {
				add(t, o, dir)
				swap()
				o.rescan(o.targets[dir])
			},
		},
		{
			name: "during a retry",
			look: func(t *testing.T, o *owner, dir, _ string, swap func()) {
				add(t, o, dir)
				o.targets[dir].stale = true
				swap()
				if failed := o.retry(); len(failed) != 0 {
					t.Fatalf("the retry returned %v", failed)
				}
			},
		},
		{
			name: "after a look at lost links",
			look: func(t *testing.T, o *owner, dir, file string, swap func()) {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				add(t, o, dir)
				rewrite(t, file, "{}")
				answer := lookAgain(t, o)
				swap()
				o.command(answer)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, link, file := linkOut(t)
			o := testOwner(t)
			c.look(t, o, dir, file, func() {
				o.b.stat = func(path string) (identity, fs.FileInfo, error) {
					if path != link {
						return identityOf(path)
					}
					o.b.stat = identityOf
					if err := os.Remove(link); err != nil {
						t.Error(err)
					}
					rewrite(t, link, "{}")
					return statFails(path, syscall.EINVAL)
				}
			})
			tg := o.targets[dir]
			if e := tg.entries[filepath.Base(link)]; e == nil || e.fd != noFD || e.lost || tg.stale || len(o.errs) != 0 {
				t.Fatalf("the entry is %+v, stale %v, errors %v; want one that is not watched yet and nothing wrong", e, tg.stale, o.errs)
			}
			o.names, o.queued = nil, map[string]bool{}
			o.collect(nextBatch(t, o))
			if e := tg.entries[filepath.Base(link)]; e.fd == noFD || e.lost || e.link || !slices.Equal(o.names, []string{link}) {
				t.Fatalf("the entry is %+v and %v was reported, want the file watched and %s", e, o.names, link)
			}
			requireTrueMap(t, o)
		})
	}
}

// WRONG: the same change being a fault of the directory because the open met it and
// not the stat.
func TestAFileThatTakesALinksNameWhileItIsOpenedIsWatched(t *testing.T) {
	dir, link, _ := linkOut(t)
	o := testOwner(t)
	met := false
	o.b.open = func(path string) (int, error) {
		if path != link || met {
			return syscall.Open(path, syscall.O_EVTONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
		}
		met = true
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		rewrite(t, link, "{}")
		return -1, syscall.EINVAL
	}
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	tg := o.targets[dir]
	if e := tg.entries[filepath.Base(link)]; !met || e == nil || e.fd != noFD || e.lost || tg.stale || len(o.errs) != 0 {
		t.Fatalf("the open met the change: %v, the entry is %+v, stale %v, errors %v; want one that is not watched yet and nothing wrong", met, e, tg.stale, o.errs)
	}
	o.collect(nextBatch(t, o))
	if e := tg.entries[filepath.Base(link)]; e.fd == noFD || e.lost || e.link || !slices.Equal(o.names, []string{link}) {
		t.Fatalf("the entry is %+v and %v was reported, want the file watched and %s", e, o.names, link)
	}
	requireDescriptors(t, "after the next listing", identify(t, link), 1)
	requireTrueMap(t, o)
}

// The listing can have seen a file, and a link has its name by the time of the
// stat.
func TestALinkThatTakesAFilesNameWhileItIsLookedAtIsLost(t *testing.T) {
	dir := tempDir(t)
	one := recordsIn(t, dir, "1.json")[1]
	file := recordsIn(t, filepath.Join(tempDir(t), "elsewhere"), "real.json")[1]
	o := testOwner(t)
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		o.b.stat = identityOf
		if err := os.Remove(one); err != nil {
			t.Error(err)
		}
		symlinkTo(t, file, one)
		return statFails(path, syscall.EINVAL)
	}
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	if e := o.targets[dir].entries["1.json"]; e == nil || !e.lost {
		t.Fatalf("the entry is %+v, want a lost link", e)
	}
	followAgain(t, o)
	requireDescriptors(t, "after the next look", identify(t, file), 1)
	requireTrueMap(t, o)
}

// followAgain does what Verify makes the owner do for a link that led nowhere, the
// answer to the look at it included. It fails if nothing asks for it.
func followAgain(t *testing.T, o *owner) {
	t.Helper()
	o.command(lookAgain(t, o))
}

// lookAgain is followAgain up to the answer, which it returns.
func lookAgain(t *testing.T, o *owner) (answer command) {
	t.Helper()
	select {
	case <-o.b.lost:
	default:
		t.Fatal("nothing asks for another look at the link")
	}
	o.followLinks()
	select {
	case answer = <-o.b.cmds:
	case <-time.After(eventWait):
		t.Fatal("the look at the link sent no answer")
	}
	return answer
}

// inLook reports whether the caller runs in the goroutine of a look at lost links,
// and not in the owner's.
func inLook() bool {
	buf := make([]byte, 1<<16)
	return bytes.Contains(buf[:runtime.Stack(buf, false)], []byte(".(*backend).look"))
}

// replacedDuringALook arms targets and the directory of a lost link. While a look
// has found the link's file and has not said so yet, another directory with a lost
// link of the same name takes the path and is armed. The file the new link leads to
// is new.
//
// answer lets that look go on. looks has a value for each look at the link. byOwner
// is called at each stat of the link by the owner after the second Arm.
func replacedDuringALook(t *testing.T, byOwner func(), targets ...model.WatchTarget) (w *Watcher, clk *ports.FakeClock, dir, link, file string, answer func(), looks chan struct{}) {
	t.Helper()
	dir, link, old := linkOut(t)
	file = old + ".new"
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	w, clk = start(t, roomy)
	looks = make(chan struct{}, 100)
	let, armed := make(chan struct{}), make(chan struct{})
	w.fsw.stat = func(path string) (identity, fs.FileInfo, error) {
		id, fi, err := identityOf(path)
		if path != link {
			return id, fi, err
		}
		if inLook() {
			looks <- struct{}{}
			<-let
			return id, fi, err
		}
		select {
		case <-armed:
			byOwner()
		default:
		}
		return id, fi, err
	}
	answered := false
	answer = func() {
		if !answered {
			answered = true
			close(let)
		}
	}
	t.Cleanup(answer)

	targets = append(targets, spine(dir))
	mustArm(t, w, targets...)
	rewrite(t, old, "{}")
	within(t, "Verify", func() { w.Verify() })
	within(t, "the look at the link", func() { <-looks })

	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	mkdir(t, dir)
	symlinkTo(t, file, link)
	requireReported(t, w, clk, dir)
	if rep := mustArm(t, w, targets...); rep.Armed != 1 {
		t.Fatalf("Arm: %+v; want the new directory armed", rep)
	}
	close(armed)
	return w, clk, dir, link, file, answer, looks
}

// WRONG: the owner following a link that no look found, because of an answer about
// another directory that had the same path. If the file system behind the new link
// does not answer, every watch is silent and every call waits.
func TestAnAnswerAboutAReplacedDirectoryIsNotFollowed(t *testing.T) {
	other := recordsIn(t, tempDir(t), "1.json")
	followed, let := make(chan struct{}, 100), make(chan struct{})
	w, clk, _, _, _, answer, _ := replacedDuringALook(t, func() {
		followed <- struct{}{}
		<-let
	}, spine(other[0]))
	released, releasing := make(chan struct{}), false
	t.Cleanup(func() { // before Stop, which waits for the owner
		close(let)
		if releasing {
			within(t, "Release, with nothing to wait for,", func() { <-released })
		}
	})

	answer()
	within(t, "the end of the look", func() {
		for len(w.fsw.looking) > 0 && len(followed) == 0 {
			time.Sleep(time.Millisecond)
		}
	})
	if n := len(followed); n != 0 {
		t.Errorf("the owner followed the new link %d times because of the old answer", n)
	}
	rewrite(t, other[1], "{}")
	if noTimerWithin(clk, eventWait) == nil {
		t.Errorf("the rewrite of %s is not reported", other[1])
	}
	releasing = true
	go func() { w.Release([]model.WatchTarget{spine(other[0])}); close(released) }()
	select {
	case <-released:
	case <-time.After(eventWait):
		t.Error("Release waits")
	}
}

// WRONG: the new directory's link staying silent because the answer about the old
// one was dropped. The first Verify after the Arm has it looked at, also when it
// comes before that answer.
func TestALostLinkOfAReplacedDirectoryGetsItsOwnLook(t *testing.T) {
	for _, during := range []bool{true, false} {
		t.Run(fmt.Sprintf("Verify during the old look %v", during), func(t *testing.T) {
			w, clk, dir, link, file, answer, looks := replacedDuringALook(t, func() {})
			rewrite(t, file, "{}")
			if during {
				if rep := w.Verify(); rep.Held != 1 || len(rep.Failed) != 0 {
					t.Fatalf("Verify: %+v; want the new directory held", rep)
				}
				answer()
				requireReported(t, w, clk, dir)
			} else {
				answer()
				within(t, "the end of the look", func() {
					for len(w.fsw.looking) > 0 {
						time.Sleep(time.Millisecond)
					}
				})
				if err := noTimerWithin(clk, quietWait); err != nil {
					t.Fatalf("the old answer: %v", err)
				}
				requireVerify(t, w, clk, dir)
			}
			if len(looks) != 1 {
				t.Errorf("%d looks at the new link, want one", len(looks))
			}
			requireVerify(t, w, clk)
			rewrite(t, file, "{}")
			requireReported(t, w, clk, link)
		})
	}
}

// The directory at the path is the same one, but the target is not: its link was
// looked at by the listing of its own Add. A new listing makes no other target, so
// the answer still counts after one, also when it made the entry anew.
func TestAnAnswerCountsForTheTargetThatWasAskedAbout(t *testing.T) {
	for _, c := range []struct {
		name  string
		then  func(t *testing.T, o *owner, dir, link string)
		found bool
	}{
		{
			name: "the same directory was added again",
			then: func(t *testing.T, o *owner, dir, _ string) {
				if err := o.add(dir); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "the entry was made anew by a listing",
			then: func(_ *testing.T, o *owner, dir, _ string) {
				was := o.targets[dir].entries["link.json"]
				o.rescan(o.targets[dir])
				if o.targets[dir].entries["link.json"] == was {
					t.Fatal("the listing kept the entry, so this case proves nothing")
				}
			},
			found: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, link, file := linkOut(t)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			o := testOwner(t)
			if err := o.add(dir); err != nil {
				t.Fatal(err)
			}
			rewrite(t, file, "{}")
			answer := lookAgain(t, o)
			renameTo(t, file, file+".away")
			c.then(t, o, dir, link)
			renameTo(t, file+".away", file)
			o.command(answer)
			if e := o.targets[dir].entries["link.json"]; e.lost == c.found || (e.fd != noFD) != c.found {
				t.Errorf("the entry is %+v; want its file watched: %v", e, c.found)
			}
			if !c.found && len(o.b.lost) != 1 {
				t.Error("nothing asks for another look at the link")
			}
			requireTrueMap(t, o)
		})
	}
}

// WRONG: an answer that is older than the last listing changing what that found.
func TestAnOldAnswerAboutALinkChangesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		then func(t *testing.T, o *owner, dir, link string) // before the answer is served
		want bool                                           // an entry is there
		lost bool                                           // it is the lost link's, as it was
	}{
		{
			name: "its target was released",
			then: func(_ *testing.T, o *owner, dir, _ string) { o.release(dir) },
		},
		{
			name: "the link was removed",
			then: func(t *testing.T, o *owner, dir, link string) {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				o.rescan(o.targets[dir])
			},
		},
		{
			name: "an ordinary file has its name",
			then: func(t *testing.T, o *owner, dir, link string) {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				rewrite(t, link, "{}")
				o.rescan(o.targets[dir])
			},
			want: true,
		},
		{
			name: "an ordinary file has its name and the directory was not listed yet",
			then: func(t *testing.T, _ *owner, _, link string) {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				rewrite(t, link, "{}")
			},
			want: true,
			lost: true,
		},
		{
			name: "the link was removed and the directory was not listed yet",
			then: func(t *testing.T, _ *owner, _, link string) {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			},
			want: true,
			lost: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, link, file := linkOut(t)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			o := testOwner(t)
			if err := o.add(dir); err != nil {
				t.Fatal(err)
			}
			rewrite(t, file, "{}")
			answer := lookAgain(t, o)
			if !slices.Equal(answer.links, []string{link}) {
				t.Fatalf("the look found %v, want %s", answer.links, link)
			}
			c.then(t, o, dir, link)
			o.names, o.queued = nil, map[string]bool{}
			o.command(answer)
			if len(o.names) != 0 || len(o.errs) != 0 || len(o.b.stale) != 0 {
				t.Errorf("the answer reported %v and %v, %d waiting; want nothing", o.names, o.errs, len(o.b.stale))
			}
			var e *watched
			if tg := o.targets[dir]; tg != nil {
				e = tg.entries[filepath.Base(link)]
			}
			if (e != nil) != c.want || e != nil && (e.lost != c.lost || e.link != c.lost) {
				t.Errorf("the entry is %+v, want one: %v, and a lost link: %v", e, c.want, c.lost)
			}
			if c.lost { // the directory's own event brings what has the name now
				o.collect(nextBatch(t, o))
				if e := o.targets[dir].entries[filepath.Base(link)]; e != nil && (e.lost || e.link || e.fd == noFD) || !slices.Equal(o.names, []string{link}) {
					t.Errorf("after the listing the entry is %+v and %v was reported, want %s and no link", e, o.names, link)
				}
			}
			requireDescriptors(t, "on the file the link led to", identify(t, file), 0)
			requireTrueMap(t, o)
		})
	}
}

// WRONG: the owner following a link that a listing has found already. That can
// wait for a file system, and there is nothing to find.
func TestAnAnswerAboutALinkThatWasFoundCostsNoLook(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	rewrite(t, file, "{}")
	answer := lookAgain(t, o)
	o.rescan(o.targets[dir])
	if !slices.Equal(o.names, []string{link}) {
		t.Fatalf("the listing reported %v, want %s", o.names, link)
	}
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		t.Errorf("the owner looked at %s", path)
		return identityOf(path)
	}
	o.command(answer)
	if !slices.Equal(o.names, []string{link}) {
		t.Errorf("the answer changed the report to %v", o.names)
	}
	requireTrueMap(t, o)
}

// WRONG: a look that ends without a word when no link leads anywhere. No other
// look could start then. And one that starts although nothing is lost.
func TestEveryLookIsAnsweredAndOnlyLostLinksStartOne(t *testing.T) {
	dir, _, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		answer := lookAgain(t, o)
		if len(o.b.looking) != 1 {
			t.Fatal("the look has ended before its answer is served")
		}
		if o.command(answer); len(answer.links) != 0 || len(o.names) != 0 || len(o.b.looking) != 0 {
			t.Fatalf("a look at a link that leads nowhere found %v and reported %v", answer.links, o.names)
		}
	}
	rewrite(t, file, "{}")
	followAgain(t, o)
	<-o.b.lost // no link is lost any more, and the owner does not know that yet
	o.followLinks()
	if len(o.b.looking)+len(o.b.lost) != 0 {
		t.Error("a look has started, or another one is asked for, with no lost link")
	}
}

// WRONG: a failure being reported by a look that ends after the directory was
// known to need another listing.
func TestALinkThatFailsInADirectoryKnownToBeStaleIsNotReported(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		if path != link {
			return identityOf(path)
		}
		return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EIO}
	}
	answer := lookAgain(t, o)
	o.rescan(o.targets[dir])
	if len(o.errs) != 1 || !o.targets[dir].stale {
		t.Fatalf("errors %v; want one, and a stale directory", o.errs)
	}
	o.command(answer)
	if len(o.names) != 0 || len(o.errs) != 1 || !o.targets[dir].stale {
		t.Errorf("reported %v and %v, stale %v; want nothing new", o.names, o.errs, o.targets[dir].stale)
	}
}

// WRONG: a link that is watched again not being reported because another one in
// its directory fails, for as long as that lasts.
func TestALinkThatIsBackIsReportedAlthoughAnotherFails(t *testing.T) {
	for _, fails := range []string{"a.json", "z.json"} { // before the link that is back, and after it
		t.Run(fails, func(t *testing.T) {
			dir, link, file := linkOut(t)
			failing := filepath.Join(dir, fails)
			symlinkTo(t, file, failing)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			o := testOwner(t)
			if err := o.add(dir); err != nil {
				t.Fatal(err)
			}
			tg := o.targets[dir]
			rewrite(t, file, "{}")
			o.b.stat = func(path string) (identity, fs.FileInfo, error) {
				if path == failing {
					return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EIO}
				}
				return identityOf(path)
			}
			followAgain(t, o)
			if !slices.Equal(o.names, []string{dir}) || tg.entries[filepath.Base(link)].fd == noFD || !tg.stale {
				t.Fatalf("reported %v, stale %v; want %s, its link watched, and another listing", o.names, tg.stale, dir)
			}

			o.names, o.queued = nil, map[string]bool{}
			if failed := o.retry(); len(failed) != 1 || !errors.Is(failed[0].err, syscall.EIO) || len(o.names) != 0 {
				t.Fatalf("the next listing returned %v and reported %v, want EIO and no report", failed, o.names)
			}
			o.b.stat = identityOf
			if failed := o.retry(); len(failed) != 0 || !slices.Equal(o.names, []string{dir}) {
				t.Fatalf("the last listing returned %v and reported %v, want %s", failed, o.names, dir)
			}
			requireTrueMap(t, o)
		})
	}
}

// WRONG: a link that leads somewhere again, and whose file cannot be opened at
// that moment, being forgotten without a word.
func TestALinkWhoseFileCannotBeOpenedAtOnceIsTriedAgain(t *testing.T) {
	for _, want := range []syscall.Errno{syscall.EMFILE, syscall.EIO} {
		t.Run(want.Error(), func(t *testing.T) {
			dir, link, file := linkOut(t)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			o := testOwner(t)
			if err := o.add(dir); err != nil {
				t.Fatal(err)
			}
			tg := o.targets[dir]
			rewrite(t, file, "{}")

			restore := func() { o.b.stat = identityOf }
			if want == syscall.EMFILE {
				restore = leaveDescriptors(t, 0)
			} else {
				o.b.stat = func(path string) (identity, fs.FileInfo, error) {
					return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: want}
				}
			}
			followAgain(t, o)
			if !tg.stale || len(o.b.stale) != 1 || !slices.Equal(o.names, []string{dir}) || len(o.errs) != 0 {
				t.Fatalf("stale %v, %d waiting, reported %v and %v; want a stale target and one report", tg.stale, len(o.b.stale), o.names, o.errs)
			}
			o.names, o.queued = nil, map[string]bool{}
			failed := o.retry()
			restore()
			if len(failed) != 1 || failed[0].path != dir || !errors.Is(failed[0].err, want) {
				t.Fatalf("the retry returned %v, want %v for %s", failed, want, dir)
			}
			if !tg.stale || len(o.names) != 0 || len(o.errs) != 0 {
				t.Fatalf("stale %v, reported %v and %v; want a stale target and no report", tg.stale, o.names, o.errs)
			}

			if failed := o.retry(); len(failed) != 0 || tg.stale {
				t.Fatalf("the next retry returned %v, stale %v", failed, tg.stale)
			}
			if !slices.Equal(o.names, []string{dir}) || tg.entries[filepath.Base(link)].fd == noFD {
				t.Fatalf("the next retry reported %v, want %s and the file watched", o.names, dir)
			}
			requireTrueMap(t, o)
		})
	}
}

// WRONG: only the failure of a look being reported, and not that it has ended.
// The link leads somewhere again, and by the next listing that is a pipe, which
// is not opened, so that listing finds nothing new.
func TestWhatAFailedLookAtALinkFoundIsReportedByTheNextListing(t *testing.T) {
	dir, _, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	rewrite(t, file, "{}")
	restore := leaveDescriptors(t, 0)
	followAgain(t, o)
	restore()
	o.names, o.queued = nil, map[string]bool{} // the failure was reported; the file can have been rewritten since
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	fifoAt(t, file)
	if failed := o.retry(); len(failed) != 0 || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("the listing returned %v and reported %v, want %s", failed, o.names, dir)
	}
}

// WRONG: a link whose file goes away between the look at it and the open being
// taken for one that cannot be opened. Nothing would follow it again.
func TestALinkWhoseFileGoesAwayBeforeTheOpenIsLost(t *testing.T) {
	for _, c := range []struct {
		name string
		gone func(t *testing.T, file string) // what the open finds in its place
		back func(t *testing.T, file string) // makes the path free again
	}{
		{
			name: "nothing is there",
			gone: func(*testing.T, string) {},
			back: func(*testing.T, string) {},
		},
		{
			name: "a loop is there",
			gone: func(t *testing.T, file string) { symlinkTo(t, file, file) },
			back: func(t *testing.T, file string) {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "its folder is a file",
			gone: func(t *testing.T, file string) {
				renameTo(t, filepath.Dir(file), filepath.Dir(file)+".away")
				rewrite(t, filepath.Dir(file), "{}")
			},
			back: func(t *testing.T, file string) {
				if err := os.Remove(filepath.Dir(file)); err != nil {
					t.Fatal(err)
				}
				renameTo(t, filepath.Dir(file)+".away", filepath.Dir(file))
			},
		},
		{
			name: "its folder may not be searched",
			gone: func(t *testing.T, file string) {
				if os.Geteuid() == 0 {
					t.Skip("root can search every directory")
				}
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(file), 0o700) })
				if err := os.Chmod(filepath.Dir(file), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			back: func(t *testing.T, file string) {
				if err := os.Chmod(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		for _, kept := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, kept=%v", c.name, kept), func(t *testing.T) {
				dir, link, file := linkOut(t)
				aside := file + ".aside"
				if !kept {
					renameTo(t, file, aside)
				}
				o := testOwner(t)
				if err := o.add(dir); err != nil {
					t.Fatal(err)
				}
				tg := o.targets[dir]
				fd := tg.entries[filepath.Base(link)].fd
				if kept == (fd == noFD) {
					t.Fatalf("the descriptor at the start is %d", fd)
				}
				if kept {
					renameTo(t, file, aside)
				}

				rewrite(t, file, "{}") // the file that the stat sees
				id, fi, err := identityOf(link)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				c.gone(t, file)
				o.b.stat = func(string) (identity, fs.FileInfo, error) { // the look before the open
					o.b.stat = identityOf
					return id, fi, nil
				}
				o.rescan(tg)
				if e := tg.entries[filepath.Base(link)]; !e.lost || e.fd != fd {
					t.Fatalf("the entry is %+v, want a lost link with descriptor %d", e, fd)
				}
				var want []string
				if kept {
					want = []string{link} // it is lost now, and was not before
				}
				if !slices.Equal(o.names, want) || len(o.errs) != 0 || tg.stale || len(o.b.lost) != 1 {
					t.Fatalf("reported %v and %v, stale %v, %d waiting; want %v and another look", o.names, o.errs, tg.stale, len(o.b.lost), want)
				}

				o.names, o.queued = nil, map[string]bool{}
				c.back(t, file)
				renameTo(t, aside, file)
				followAgain(t, o)
				if tg.stale || !slices.Equal(o.names, []string{dir}) {
					t.Fatalf("reported %v, stale %v; want %s and nothing wrong", o.names, tg.stale, dir)
				}
				if e := tg.entries[filepath.Base(link)]; e.lost || e.fd == noFD {
					t.Fatalf("the entry is %+v, want the file watched", e)
				}
				requireTrueMap(t, o)
			})
		}
	}
}

// A link to a file that may not be read leads somewhere. Verify does not try to
// open that file every time.
func TestALinkToAnUnreadableFileIsNotLost(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	dir, link, file := linkOut(t)
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	if e := o.targets[dir].entries[filepath.Base(link)]; e.fd != noFD || e.lost || len(o.b.lost) != 0 {
		t.Errorf("the entry is %+v and %d waiting; want no descriptor and no other look", e, len(o.b.lost))
	}
}

// Only a symlink can lead nowhere. An ordinary file whose stat or open finds
// nothing had gone, and its name is in use again.
func TestOnlyASymlinkThatLeadsNowhereIsLost(t *testing.T) {
	for _, c := range []struct {
		name          string
		statErr, open error
		link          bool // what a symlink is; an ordinary file is never lost
	}{
		{"nothing failed", nil, nil, false},
		{"the stat found nothing", syscall.ENOENT, nil, true},
		{"the stat may not search", syscall.EACCES, nil, true},
		{"the open found nothing", nil, syscall.ENOENT, true},
		{"the open found a loop", nil, syscall.ELOOP, true},
		{"the open found a file in place of a folder", nil, syscall.ENOTDIR, true},
		{"the open found a name that is too long", nil, syscall.ENAMETOOLONG, true},
		{"the file may not be read", nil, syscall.EACCES, false},
		{"the open may not search, says a second stat", syscall.EACCES, syscall.EACCES, true},
		{"no descriptors were left", nil, syscall.EMFILE, false},
		{"the stat met a change", &fs.PathError{Op: "stat", Err: syscall.EINVAL}, nil, true},
		{"the open met a change", nil, &fs.PathError{Op: "open", Err: syscall.EINVAL}, true},
		{"the file cannot be registered", nil, &fs.PathError{Op: "watch", Err: syscall.EINVAL}, false},
	} {
		if got := isLost(fs.ModeSymlink|0o777, c.statErr, c.open); got != c.link {
			t.Errorf("%s: a symlink is lost: %v, want %v", c.name, got, c.link)
		}
		if isLost(0o600, c.statErr, c.open) {
			t.Errorf("%s: an ordinary file is lost", c.name)
		}
	}
}

// EINVAL is no fault of an entry that is a link, or was one when it was listed.
func TestOnlyALinkCanChangeWhileItIsFollowed(t *testing.T) {
	stat, open := error(&fs.PathError{Op: "stat", Err: syscall.EINVAL}), error(&fs.PathError{Op: "open", Err: syscall.EINVAL})
	for _, c := range []struct {
		name          string
		listed        bool // as a link
		mode          fs.FileMode
		statErr, open error
		want          bool
	}{
		{"a listed link that a stat followed is a file now", true, 0o600, stat, nil, true},
		{"a listed link that an open followed is a file now", true, 0o600, nil, open, true},
		{"a listed file that a stat followed is a link now", false, fs.ModeSymlink, stat, nil, true},
		{"a listed file that an open followed is a link now", false, fs.ModeSymlink, nil, open, true},
		{"the stat of a file", false, 0o600, stat, nil, false},
		{"the open of a file", false, 0o600, nil, open, false},
		{"a link that leads nowhere", true, fs.ModeSymlink, syscall.ENOENT, nil, false},
		{"a link whose file cannot be registered", true, fs.ModeSymlink, nil, &fs.PathError{Op: "watch", Err: syscall.EINVAL}, false},
	} {
		if got := swapped(c.listed, c.mode, c.statErr, c.open); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The file behind a lost link can lose its last name at any time. The kernel's
// event for that is enough to close it: nothing here calls Verify.
func TestAKeptFileThatLosesItsLastNameIsClosedWithoutVerify(t *testing.T) {
	for _, c := range []struct {
		name string
		gone func(t *testing.T, kept string)
	}{
		{
			name: "it is deleted",
			gone: func(t *testing.T, kept string) {
				if err := os.Remove(kept); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "another file is renamed over it",
			gone: func(t *testing.T, kept string) {
				rewrite(t, kept+".new", "{}")
				renameTo(t, kept+".new", kept)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, link, file := linkOut(t)
			object, kept := identify(t, file), file+".away"
			w, clk := start(t, roomy)
			mustArm(t, w, spine(dir))
			if err := os.Link(file, file+".second"); err != nil {
				t.Fatal(err)
			}
			renameTo(t, file, kept)
			listAgain(t, w, clk, dir)
			requireDescriptors(t, "while the file has two names", object, 1)
			if err := os.Remove(file + ".second"); err != nil {
				t.Fatal(err)
			}
			flushIfAny(t, w, clk, base.Add(DefaultWindow))
			requireDescriptors(t, "while the file has one name", object, 1)

			c.gone(t, kept)
			requireReported(t, w, clk, link)
			requireDescriptors(t, "after the last name went", object, 0)

			rewrite(t, file, "{}") // the link is still followed
			requireVerify(t, w, clk, dir)
		})
	}
}

// The same for a directory. fstat fails for one that was removed, so the owner's
// own record has to say that it is closed.
func TestAKeptDirectoryThatIsRemovedIsClosedByItsEvent(t *testing.T) {
	root := tempDir(t)
	dir, folder := mkdir(t, filepath.Join(root, "sessions")), mkdir(t, filepath.Join(root, "elsewhere"))
	symlinkTo(t, folder, filepath.Join(dir, "link"))
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	renameTo(t, folder, folder+".away")
	o.collect(nextBatch(t, o))
	if e := o.targets[dir].entries["link"]; e.fd == noFD || !e.lost {
		t.Fatalf("the entry is %+v, want a lost link that keeps its directory", e)
	}
	if err := os.Remove(folder + ".away"); err != nil {
		t.Fatal(err)
	}
	o.collect(nextBatch(t, o))
	if e := o.targets[dir].entries["link"]; e.fd != noFD || !e.lost || len(o.open) != 1 {
		t.Errorf("the entry is %+v and %d descriptors are open; want a lost link and only the directory open", e, len(o.open))
	}
}

// fstat fails for a directory that was removed, so its descriptor cannot be
// counted by what it is open on. The owner's own record says that it is closed.
func TestARemovedDirectoryBehindALinkIsClosed(t *testing.T) {
	root := tempDir(t)
	dir, folder := mkdir(t, filepath.Join(root, "sessions")), mkdir(t, filepath.Join(root, "elsewhere"))
	symlinkTo(t, folder, filepath.Join(dir, "link"))
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	if len(o.open) != 2 {
		t.Fatalf("%d descriptors are open, want the directory and the one behind the link", len(o.open))
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	o.rescan(o.targets[dir])
	if e := o.targets[dir].entries["link"]; e.fd != noFD || !e.lost || len(o.open) != 1 {
		t.Errorf("the entry is %+v and %d descriptors are open; want a lost link and only the directory open", e, len(o.open))
	}
}

// WRONG: following the links of a directory that took the armed one's place, and
// holding their files for a target that does not have them.
func TestTheLinksOfAnotherDirectoryAreNotFollowed(t *testing.T) {
	dir, link, file := linkOut(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(file), "other.json")
	rewrite(t, other, "{}")
	renameTo(t, dir, dir+".away")
	symlinkTo(t, other, filepath.Join(mkdir(t, dir), filepath.Base(link)))
	followAgain(t, o)
	if o.targets[dir].stale || len(o.names) != 0 {
		t.Fatalf("reported %v, stale %v; want nothing", o.names, o.targets[dir].stale)
	}
	requireDescriptors(t, "on the other directory's file", identify(t, other), 0)

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	renameTo(t, dir+".away", dir)
	rewrite(t, file, "{}")
	followAgain(t, o)
	if o.targets[dir].stale || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("reported %v, stale %v; want %s and nothing wrong", o.names, o.targets[dir].stale, dir)
	}
	requireTrueMap(t, o)
}

// A file that is replaced between the listing's two looks at it is no link.
// Nothing keeps the old one open, and Verify does not look at it again.
func TestAnOrdinaryFileWhoseStatFailsIsNotALostLink(t *testing.T) {
	dir := tempDir(t)
	one := recordsIn(t, dir, "1.json")[1]
	object := identify(t, one)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.ENOENT}
	}
	o.rescan(o.targets[dir])
	requireDescriptors(t, "after the rescan", object, 0)
	if e := o.targets[dir].entries["1.json"]; e == nil || e.fd != noFD || e.lost {
		t.Errorf("the entry is %+v, want one without a descriptor that is not lost", e)
	}
	if len(o.b.stale)+len(o.b.lost) != 0 || len(o.errs) != 0 || !slices.Equal(o.names, []string{one}) {
		t.Errorf("%d waiting, errors %v, reported %v; want only %s", len(o.b.stale)+len(o.b.lost), o.errs, o.names, one)
	}
}

// A file can be rewritten after a read and before the retry that finds it, so a
// retry reports the directory once for the files it opened, also when it fails on
// another. One that finds nothing reports nothing. And only a target that needs
// it is listed again.
func TestARetryReportsTheDirectoryOnceForWhatItFinds(t *testing.T) {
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
	if !slices.Equal(o.names, []string{dir}) || len(o.errs) != 0 {
		t.Fatalf("a retry that opened two files and failed on one sent %v and %v, want only %s", o.names, o.errs, dir)
	}
	o.names, o.queued = nil, map[string]bool{}
	restore = leaveDescriptors(t, 0)
	failed = o.retry()
	restore()
	if len(failed) != 1 || len(o.names) != 0 || len(o.errs) != 0 {
		t.Fatalf("a retry that found nothing returned %v and sent %v and %v, want the failure and no report", failed, o.names, o.errs)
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

// WRONG: a report for a file that a retry found and could not open. It comes when
// the file is watched, and a second one would say nothing new.
func TestARetryDoesNotReportAFileItCouldNotOpen(t *testing.T) {
	dir := tempDir(t)
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	restore := leaveDescriptors(t, 0)
	o.rescan(o.targets[dir])
	restore()
	recordsIn(t, dir, "1.json")

	restore = leaveDescriptors(t, 2)                              // the listing takes both and gives them back
	o.b.stat = func(path string) (identity, fs.FileInfo, error) { // then nothing is left for the open
		for range 2 {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Errorf("taking the last descriptors: %v", err)
				continue
			}
			t.Cleanup(func() { f.Close() })
		}
		return identityOf(path)
	}
	failed := o.retry()
	restore()
	o.b.stat = identityOf
	if e := o.targets[dir].entries["1.json"]; e == nil || e.fd != noFD {
		t.Fatalf("the entry is %+v, want the file found and not opened", e)
	}
	if len(failed) != 1 || !errors.Is(failed[0].err, syscall.EMFILE) || len(o.names) != 0 {
		t.Fatalf("the retry returned %v and reported %v, want EMFILE and no report", failed, o.names)
	}
	if failed := o.retry(); len(failed) != 0 || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("the next retry returned %v and reported %v, want %s", failed, o.names, dir)
	}
	requireTrueMap(t, o)
}

// WRONG: what a retry reported beside a failure being reported again when the
// failure ends.
func TestTheEndOfAFailureIsNotReported(t *testing.T) {
	dir := tempDir(t)
	one := recordsIn(t, dir, "1.json")[1]
	o := testOwner(t)
	if err := o.add(dir); err != nil {
		t.Fatal(err)
	}
	o.b.stat = func(path string) (identity, fs.FileInfo, error) {
		if path == one {
			return identity{}, nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EIO}
		}
		return identityOf(path)
	}
	o.rescan(o.targets[dir])
	recordsIn(t, dir, "2.json")
	if failed := o.retry(); len(failed) != 1 || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("the retry returned %v and reported %v, want one failure and %s", failed, o.names, dir)
	}
	o.names, o.queued = nil, map[string]bool{}
	o.b.stat = identityOf
	if failed := o.retry(); len(failed) != 0 || len(o.names) != 0 {
		t.Fatalf("the retry after the failure returned %v and reported %v, want nothing", failed, o.names)
	}
	requireTrueMap(t, o)
}

// A retry reports the files it opened, and not yet the one that it found and could
// not open. The next full listing reports that, even when it is a rescan that
// finds nothing new. And a retry that finds nothing missing has nothing to say.
func TestWhatARetryFoundAndCouldNotOpenIsReportedByTheNextFullListing(t *testing.T) {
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
	if len(failed) != 1 || !slices.Equal(o.names, []string{dir}) {
		t.Fatalf("a retry without room for every file returned %v and reported %v, want one failure and %s", failed, o.names, dir)
	}
	o.names, o.queued = nil, map[string]bool{}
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
