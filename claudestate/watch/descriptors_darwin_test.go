package watch

// On darwin a watch is an open descriptor: one on the directory and one on
// each file in it. These tests count those descriptors directly, by the object
// each one is open on. The lowest free number cannot stand in for that count:
// it says nothing about a file left open above it.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/MadAppGang/magmux/claudestate/model"
)

// maxScanned bounds the scan when the soft limit is very large or infinite.
// The kernel gives a new descriptor the lowest free number, so a number at or
// above the bound is used only while every number below it is taken. This
// process holds a few dozen descriptors at most.
const maxScanned = 1 << 16

// fileID names an object whatever its path is now.
type fileID struct {
	dev int32
	ino uint64
}

// watchedFile is an object a watcher may hold open. The path is the one it had
// when it was identified, and is only for messages.
type watchedFile struct {
	path string
	id   fileID
}

// identify follows symlinks, as the open behind a watch does.
func identify(t *testing.T, paths ...string) []watchedFile {
	t.Helper()
	var out []watchedFile
	for _, p := range paths {
		var st syscall.Stat_t
		if err := syscall.Stat(p, &st); err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		out = append(out, watchedFile{path: p, id: fileID{dev: st.Dev, ino: st.Ino}})
	}
	return out
}

// descriptorsOn counts this process's open descriptors on each file, in order.
// It asks fstat about every number the process may have open.
func descriptorsOn(t *testing.T, files []watchedFile) []int {
	t.Helper()
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatalf("reading RLIMIT_NOFILE: %v", err)
	}
	open := map[fileID]int{}
	for fd := 0; fd < int(min(lim.Cur, maxScanned)); fd++ {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil {
			open[fileID{dev: st.Dev, ino: st.Ino}]++
		}
	}
	counts := make([]int, len(files))
	for i, f := range files {
		counts[i] = open[f.id]
	}
	return counts
}

// requireDescriptors fails unless every file has exactly want descriptors open.
func requireDescriptors(t *testing.T, when string, files []watchedFile, want int) {
	t.Helper()
	total, wrong := 0, false
	var b strings.Builder
	for i, n := range descriptorsOn(t, files) {
		total += n
		wrong = wrong || n != want
		fmt.Fprintf(&b, "\n  %d on %s", n, files[i].path)
	}
	if wrong {
		t.Fatalf("%s: %d descriptors are open on %d watched files, want %d on each:%s",
			when, total, len(files), want, b.String())
	}
}

// WRONG: a Stop that ends the watcher and leaves its files open. Nothing
// reports it, and a process that starts watchers again and again runs out of
// descriptors.
func TestStopClosesEveryWatchedDescriptor(t *testing.T) {
	for _, c := range []struct {
		name string
		// setup builds the tree under root. It returns the directory to arm and
		// every path that must have one descriptor while it is armed.
		setup func(t *testing.T, root string) (target string, held []string)
		// change runs between the arm and the Stop. It returns the paths it
		// created, which the watcher may or may not have opened yet.
		change func(t *testing.T, target string) (created []string)
	}{
		{
			name: "a plain directory",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
		},
		{
			name: "a file created just before Stop",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
			change: func(t *testing.T, target string) []string {
				p := filepath.Join(target, "new.json")
				rewrite(t, p, "{}")
				return []string{p}
			},
		},
		{
			name: "a directory renamed while held",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
			change: func(t *testing.T, target string) []string {
				if err := os.Rename(target, target+".moved"); err != nil {
					t.Fatal(err)
				}
				return nil
			},
		},
		{
			name: "a target that is a symlink to a directory",
			setup: func(t *testing.T, root string) (string, []string) {
				dir, link := filepath.Join(root, "real"), filepath.Join(root, "link")
				held := recordsIn(t, dir, "1.json", "2.json", "3.json")
				symlinkTo(t, dir, link)
				return link, held
			},
		},
		{
			name: "an entry that is a symlink to a file",
			setup: func(t *testing.T, root string) (string, []string) {
				elsewhere := recordsIn(t, filepath.Join(root, "elsewhere"), "real.json")[1]
				dir := filepath.Join(root, "sessions")
				held := recordsIn(t, dir, "1.json")
				symlinkTo(t, elsewhere, filepath.Join(dir, "link.json"))
				return dir, append(held, elsewhere)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			target, held := c.setup(t, tempDir(t))
			files := identify(t, held...)
			w, _ := start(t, roomy)
			mustArm(t, w, spine(target))
			// A count that sees nothing would also pass after Stop.
			requireDescriptors(t, "while armed", files, 1)

			if c.change != nil {
				files = append(files, identify(t, c.change(t, target)...)...)
			}
			w.Stop()
			requireDescriptors(t, "after Stop", files, 0)
		})
	}
}

// recordsIn makes dir with the named files in it, and returns dir and them.
func recordsIn(t *testing.T, dir string, names ...string) []string {
	t.Helper()
	out := []string{mkdir(t, dir)}
	for _, n := range names {
		p := filepath.Join(dir, n)
		rewrite(t, p, "{}")
		out = append(out, p)
	}
	return out
}

func symlinkTo(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func renameTo(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// replaceAndVerify moves the armed directory away, puts another in its place
// and runs Verify. It fails unless the watch moved with the path: nothing open
// on the old files, one descriptor on each new one. It returns the new files.
func replaceAndVerify(t *testing.T, w *Watcher, dir string, old []watchedFile) []watchedFile {
	t.Helper()
	renameTo(t, dir, dir+".old")
	now := identify(t, recordsIn(t, dir, "1.json", "2.json")...)
	if rep := w.Verify(); len(rep.Failed) != 0 {
		t.Fatalf("Verify after a replacement: %v", rep.Failed)
	}
	requireDescriptors(t, "after Verify, on the replaced directory", old, 0)
	requireDescriptors(t, "after Verify, on its replacement", now, 1)
	return now
}

// WRONG: a Release that ends a watch and leaves its files open. The watcher
// keeps running, so nothing closes them later.
func TestReleaseClosesEveryWatchedDescriptor(t *testing.T) {
	for _, c := range []struct {
		name string
		// setup builds the tree under root. It returns the directory to arm and
		// every path that must have one descriptor while it is armed.
		setup func(t *testing.T, root string) (target string, held []string)
		// change runs between the arm and the Release. It returns more files
		// that must not be open after it.
		change func(t *testing.T, w *Watcher, target string, held []watchedFile) []watchedFile
	}{
		{
			name: "a plain directory",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
		},
		{
			name: "a file created just before Release",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
			change: func(t *testing.T, _ *Watcher, target string, _ []watchedFile) []watchedFile {
				p := filepath.Join(target, "new.json")
				rewrite(t, p, "{}")
				return identify(t, p)
			},
		},
		{
			name: "a target replaced, then verified",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
			change: replaceAndVerify,
		},
		{
			name: "a directory renamed while held",
			setup: func(t *testing.T, root string) (string, []string) {
				dir := filepath.Join(root, "sessions")
				return dir, recordsIn(t, dir, "1.json", "2.json", "3.json")
			},
			change: func(t *testing.T, _ *Watcher, target string, _ []watchedFile) []watchedFile {
				renameTo(t, target, target+".moved")
				return nil
			},
		},
		{
			name: "a target that is a symlink to a directory",
			setup: func(t *testing.T, root string) (string, []string) {
				dir, link := filepath.Join(root, "real"), filepath.Join(root, "link")
				held := recordsIn(t, dir, "1.json", "2.json", "3.json")
				symlinkTo(t, dir, link)
				return link, held
			},
		},
		{
			name: "an entry that is a symlink to a file",
			setup: func(t *testing.T, root string) (string, []string) {
				elsewhere := recordsIn(t, filepath.Join(root, "elsewhere"), "real.json")[1]
				dir := filepath.Join(root, "sessions")
				held := recordsIn(t, dir, "1.json")
				symlinkTo(t, elsewhere, filepath.Join(dir, "link.json"))
				return dir, append(held, elsewhere)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tempDir(t)
			target, held := c.setup(t, root)
			files := identify(t, held...)
			keptDir := filepath.Join(root, "kept")
			kept := identify(t, recordsIn(t, keptDir, "1.json")...)

			w, _ := start(t, roomy)
			mustArm(t, w, spine(target), jobDir(keptDir))
			requireDescriptors(t, "while armed", files, 1)
			if c.change != nil {
				files = append(files, c.change(t, w, target, files)...)
			}

			w.Release([]model.WatchTarget{jobDir(keptDir)})
			requireDescriptors(t, "after Release", files, 0)
			requireDescriptors(t, "after Release, on the kept target", kept, 1)
			if w.Stopped() {
				t.Fatal("the watcher stopped: Release was to close the files, not Stop")
			}
		})
	}
}

func TestStopClosesAReplacedTarget(t *testing.T) {
	dir := filepath.Join(tempDir(t), "sessions")
	old := identify(t, recordsIn(t, dir, "1.json", "2.json", "3.json")...)
	w, _ := start(t, roomy)
	mustArm(t, w, spine(dir))
	requireDescriptors(t, "while armed", old, 1)
	now := replaceAndVerify(t, w, dir, old)
	w.Stop()
	requireDescriptors(t, "after Stop", append(old, now...), 0)
}

// leaveDescriptors lowers the soft limit so that exactly n more descriptors
// can be opened. restore puts the limit back; it also runs at the test's end.
func leaveDescriptors(t *testing.T, n int) (restore func()) {
	t.Helper()
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
		t.Fatalf("reading RLIMIT_NOFILE: %v", err)
	}
	fd := 0
	for free := 0; ; fd++ {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil {
			continue
		}
		if free == n {
			break
		}
		free++
	}
	restore = func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &was); err != nil {
			t.Errorf("restoring RLIMIT_NOFILE: %v", err)
		}
	}
	t.Cleanup(restore)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: uint64(fd), Max: was.Max}); err != nil {
		t.Fatalf("lowering RLIMIT_NOFILE to %d: %v", fd, err)
	}
	return restore
}

// WRONG: a failed Arm that keeps the files it had opened. Nothing holds the
// target, so nothing releases them, and the next Arm finds a half-made watch.
func TestAnArmThatRunsOutOfDescriptorsLeavesNoneOpen(t *testing.T) {
	dir := filepath.Join(tempDir(t), "sessions")
	paths := recordsIn(t, dir, "1.json", "2.json", "3.json", "4.json", "5.json", "6.json")
	files := identify(t, paths...)
	w, clk := start(t, roomy)

	restore := leaveDescriptors(t, 4) // the directory and three of its six files
	rep := w.Arm([]model.WatchTarget{spine(dir)})
	restore()

	if rep.Armed != 0 || len(rep.Failed) != 1 || rep.Failed[0].Kind != model.ProblemWatchLimit || !contains(rep.Failed[0].Detail, "EMFILE") {
		t.Fatalf("Arm with four descriptors left: %+v; want one watch-limit problem that names EMFILE", rep)
	}
	requireDescriptors(t, "after the failed Arm", files, 0)

	mustArm(t, w, spine(dir))
	requireDescriptors(t, "after the next Arm", files, 1)
	last := paths[len(paths)-1]
	rewrite(t, last, "{}")
	requireReported(t, w, clk, last)
}
