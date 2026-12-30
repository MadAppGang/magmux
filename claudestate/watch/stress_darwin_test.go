//go:build darwin && watchstress

package watch

// A stress run of the darwin watcher: it starts and ends watches as fast as it
// can while the watched files change. It looks for a descriptor that stays
// open, and for a close(2) that never returns.
//
//	go test -c -tags watchstress -o watch.test ./watch
//	WATCH_STRESS_FOR=20s ./watch.test -test.v -test.run '^TestStress$' > out.txt &
//
// Nothing can end a process with a thread stuck in close(2), and whoever waits
// for that process waits for ever. So run it in the background and read the
// file. Every result is one line that starts with "STRESS" and goes straight to
// stdout, before anything here tries to end the process.
//
// It uses the Watcher's exported API only, and no part of a backend, so it can
// be compiled against another one. Another backend can leave such a process
// behind, one that nothing can end. So do that only on a machine that is thrown
// away afterwards, never on your own.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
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

const (
	stressFor = 20 * time.Second // each case, unless WATCH_STRESS_FOR says otherwise
	hungAfter = 30 * time.Second // a cycle takes milliseconds
	// minCycles is how many cycles a case must do. A case that does fewer has
	// tried too few interleavings for its silence to mean anything.
	minCycles = 200
	// After a churn the watcher counts as at rest when it has reported nothing for
	// restFor, many times its coalescing window. settleWithin bounds each wait for
	// that, and the wait for the events of the last rewrites. It is below hungAfter.
	restFor      = 10 * DefaultWindow
	settleWithin = 10 * time.Second
	settleRounds = 3
)

func TestStress(t *testing.T) {
	d := stressFor
	if v := os.Getenv("WATCH_STRESS_FOR"); v != "" {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			t.Fatalf("WATCH_STRESS_FOR: %v", err)
		}
	}
	t.Run("rule", testPassing)
	for _, c := range []struct {
		name string
		run  func(s *stress, d time.Duration)
	}{
		{"stop", stressStop},
		{"release", stressRelease},
		{"replace", stressReplace},
		{"churn", stressChurn},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newStress(t, c.name)
			defer func() {
				if t.Failed() {
					s.say("FAILED at cycle %d", s.n)
				}
			}()
			c.run(s, d)
			s.finish()
			s.say("DONE %d cycles", s.n)
		})
	}
}

// stress is one case. Only the test's goroutine uses it.
type stress struct {
	t     *testing.T
	name  string
	root  string
	n     int           // cycles done, and so the number of the one running
	beats chan int      // to the watchdog: a cycle begins
	w     *Watcher      // the current one; those before it have stopped
	hear  func()        // ends the taking of w's events: the caller gets those from then on. Once for each w.
	files []watchedFile // every file the watcher may have opened
	// The descriptors in use when the case began: with no watcher, and with one
	// that holds nothing.
	none, idle map[int]bool
	passed     int // problems of Verify that verifyBesideChurn let pass
}

func newStress(t *testing.T, name string) *stress {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &stress{t: t, name: name, root: root, beats: make(chan int)}
	go s.watchdog()
	// Cleanups run last in, first out: the watchdog outlives the Stop.
	t.Cleanup(func() { close(s.beats) })
	t.Cleanup(func() {
		if s.w != nil {
			s.w.Stop()
		}
	})
	// The runtime opens a kqueue of its own when a goroutine first waits on a
	// timer, and never closes it. This wait has it open before the count, also when
	// the watchdog has not come to its own wait yet.
	time.Sleep(time.Millisecond)
	s.none = descriptorsInUse(t)
	s.begin()
	s.idle = descriptorsInUse(t)
	s.w.Stop()
	return s
}

func (s *stress) say(format string, args ...any) {
	fmt.Fprintf(os.Stdout, "STRESS "+s.name+": "+format+"\n", args...)
}

// watchdog ends the process when no cycle begins for hungAfter. Its exit does
// not work when a thread is stuck in the kernel, so it speaks first.
func (s *stress) watchdog() {
	n := 0
	hung := time.NewTimer(hungAfter)
	defer hung.Stop()
	for {
		select {
		case beat, ok := <-s.beats:
			if !ok {
				return
			}
			n = beat
			hung.Reset(hungAfter)
		case <-hung.C:
			s.say("HUNG at cycle %d", n)
			stacks := make([]byte, 1<<20)
			os.Stdout.Write(stacks[:runtime.Stack(stacks, true)])
			os.Exit(1)
		}
	}
}

// cycles runs cycle again and again for d.
func (s *stress) cycles(d time.Duration, cycle func()) {
	for end := time.Now().Add(d); time.Now().Before(end); s.n++ {
		s.beats <- s.n
		cycle()
	}
	s.beats <- s.n
}

// finish ends the last watch and fails the case if that leaves a file open, or
// if there were too few cycles.
func (s *stress) finish() {
	s.t.Helper()
	s.w.Release(nil)
	s.requireNoneOpen("after the last Release")
	if !s.w.Stopped() {
		// Before the Stop, which can close what a Release left open.
		s.requireNoneAdded("after the last Release", s.idle)
	}
	s.w.Stop()
	s.requireNoneOpen("after the last Stop")
	s.requireNoneAdded("after the last Stop", s.none)
	if s.n < minCycles {
		s.t.Fatalf("only %d cycles, want %d at least: this machine is too slow for the time given", s.n, minCycles)
	}
}

func (s *stress) requireNoneOpen(when string) {
	s.t.Helper()
	open := 0
	var some strings.Builder
	for i, n := range descriptorsOn(s.t, s.files) {
		if n == 0 {
			continue
		}
		if open++; open <= 20 {
			fmt.Fprintf(&some, "\n  %d on %s", n, s.files[i].path)
		}
	}
	if open > 0 {
		s.t.Fatalf("%s: %d of %d files are still open:%s", when, open, len(s.files), some.String())
	}
}

// requireNoneAdded fails the case unless as many descriptors are in use as in
// before. It says nothing about what they are open on, and so it also sees one
// on a directory that was removed: fstat can fail on that, and requireNoneOpen
// then misses it.
func (s *stress) requireNoneAdded(when string, before map[int]bool) {
	s.t.Helper()
	now := descriptorsInUse(s.t)
	if len(now) == len(before) {
		return
	}
	var added []int
	for fd := range now {
		if !before[fd] {
			added = append(added, fd)
		}
	}
	slices.Sort(added)
	s.t.Fatalf("%s: %d descriptors are in use, and %d were before the case; the first new ones: %v",
		when, len(now), len(before), added[:min(len(added), 20)])
}

// descriptorsInUse asks fcntl about every number the process may have open. It
// answers for each number in use, whatever that is open on.
func descriptorsInUse(t *testing.T) map[int]bool {
	t.Helper()
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatalf("reading RLIMIT_NOFILE: %v", err)
	}
	used := map[int]bool{}
	for fd := range int(min(lim.Cur, maxScanned)) {
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0); errno == 0 {
			used[fd] = true
		}
	}
	return used
}

// begin starts a watcher and takes its events. The one before it must have
// stopped.
func (s *stress) begin() {
	s.t.Helper()
	w, err := Start(Config{Clock: unboundedStop{ports.RealClock()}, Budget: Budget{Descriptors: 1 << 20}})
	if err != nil {
		s.t.Fatalf("cycle %d: Start: %v", s.n, err)
	}
	s.w = w
	enough, ended := make(chan struct{}), make(chan struct{})
	s.hear = func() {
		close(enough)
		<-ended
	}
	go func() {
		defer close(ended)
		for {
			select {
			case _, ok := <-w.Events():
				if !ok {
					return
				}
			case <-enough:
				return
			}
		}
	}()
}

// unboundedStop is a clock on which only the coalescing window ever ends. Stop
// gives up on a backend that does not close within a longer bound, and it does
// not say so. Here such a Stop must be seen, so it waits and the watchdog ends
// it.
type unboundedStop struct{ ports.Clock }

func (c unboundedStop) NewTimer(d time.Duration) ports.Timer {
	if d > DefaultWindow {
		d = 24 * time.Hour
	}
	return c.Clock.NewTimer(d)
}

// arm fails the case unless the watcher then holds every target.
func (s *stress) arm(targets ...model.WatchTarget) {
	s.t.Helper()
	if rep := s.w.Arm(targets); rep.Armed+rep.Held != len(targets) {
		s.t.Fatalf("cycle %d: Arm: %+v", s.n, rep)
	}
}

func (s *stress) verify() {
	s.t.Helper()
	if rep := s.w.Verify(); len(rep.Failed) != 0 {
		s.t.Fatalf("cycle %d: Verify: %+v", s.n, rep)
	}
}

// verifyBesideChurn is verify, but it lets the problems pass that the churn
// itself can cause. settle then shows that none of them lasts.
func (s *stress) verifyBesideChurn() {
	s.t.Helper()
	rep := s.w.Verify()
	if !passing(rep.Failed, s.w.Holds) {
		s.t.Fatalf("cycle %d: Verify: %+v", s.n, rep)
	}
	s.passed += len(rep.Failed)
}

// passing reports whether every problem of a Verify is one that can come from a
// name that changes while it is looked up. macOS can answer EINVAL to a stat or an
// open of a name that is a link when the lookup starts and a file when it ends. If
// the watcher finds a file there before and after, it cannot know about the link.
// It reports the error, keeps the directory, and looks again at the next Verify.
//
// So the directory must still be held, and the error must be about a name in it
// that the churn makes a link of. The whole text is compared.
func passing(failed []model.Problem, holds func(dir string) bool) bool {
	for _, p := range failed {
		if p.Scope != model.ScopeWatch || p.Kind != model.ProblemWatchArm || !holds(p.Path) {
			return false
		}
		var details []string
		for _, name := range churnNames {
			for _, op := range []string{"stat", "open"} {
				err := fs.PathError{Op: op, Path: filepath.Join(p.Path, name), Err: syscall.EINVAL}
				details = append(details, err.Error())
			}
		}
		if !slices.Contains(details, p.Detail) {
			return false
		}
	}
	return true
}

func testPassing(t *testing.T) {
	const dir, other, dropped = "/r/d0", "/r/d1", "/r/d2"
	holds := func(path string) bool { return path == dir || path == other }
	at := func(target, op, path string, err error) model.Problem {
		return model.Problem{
			Scope: model.ScopeWatch, Kind: model.ProblemWatchArm, Path: target,
			Detail: (&fs.PathError{Op: op, Path: path, Err: err}).Error(),
		}
	}
	entry := at(dir, "stat", dir+"/3", syscall.EINVAL)
	limit := entry
	limit.Kind = model.ProblemWatchLimit
	elsewhere := entry
	elsewhere.Scope = model.ScopeHost
	longer := entry
	longer.Detail += ": and more"
	for _, c := range []struct {
		name   string
		failed []model.Problem
		want   bool
	}{
		{"none", nil, true},
		{"an entry, by stat", []model.Problem{entry}, true},
		{"an entry, by open", []model.Problem{at(dir, "open", dir+"/3", syscall.EINVAL)}, true},
		{"an entry in each of two directories", []model.Problem{entry, at(other, "stat", other+"/7", syscall.EINVAL)}, true},
		{"the directory itself", []model.Problem{at(dir, "stat", dir, syscall.EINVAL)}, false},
		{"a listing of the directory", []model.Problem{at(dir, "open", dir, syscall.EINVAL)}, false},
		{"another error on an entry", []model.Problem{at(dir, "stat", dir+"/3", syscall.EIO)}, false},
		{"no descriptors left", []model.Problem{at(dir, "open", dir+"/3", syscall.EMFILE)}, false},
		{"a look at the link itself", []model.Problem{at(dir, "lstat", dir+"/3", syscall.EINVAL)}, false},
		{"a registration", []model.Problem{at(dir, "watch", dir+"/3", syscall.EINVAL)}, false},
		{"a name that is never a link", []model.Problem{at(dir, "stat", dir+"/"+keptName, syscall.EINVAL)}, false},
		{"an entry of another directory", []model.Problem{at(dir, "stat", other+"/3", syscall.EINVAL)}, false},
		{"a directory that is not held any more", []model.Problem{at(dropped, "stat", dropped+"/3", syscall.EINVAL)}, false},
		{"another kind", []model.Problem{limit}, false},
		{"another scope", []model.Problem{elsewhere}, false},
		{"a longer text", []model.Problem{longer}, false},
		{"a mix", []model.Problem{entry, at(other, "stat", other+"/3", syscall.EIO)}, false},
		{"a mix, the other way round", []model.Problem{at(other, "stat", other+"/3", syscall.EIO), entry}, false},
		{"a mix with the directory itself", []model.Problem{entry, at(other, "stat", other, syscall.EINVAL)}, false},
	} {
		if got := passing(c.failed, holds); got != c.want {
			t.Errorf("%s: passing is %v, want %v: %v", c.name, got, c.want, c.failed)
		}
	}
}

// rest waits until the watcher has nothing more to report.
func (s *stress) rest() {
	s.t.Helper()
	for end := time.Now().Add(settleWithin); time.Now().Before(end); {
		select {
		case _, ok := <-s.w.Events():
			if !ok {
				s.t.Fatal("after the churn: the watcher has stopped")
			}
		case <-time.After(restFor):
			return
		}
	}
	s.t.Fatalf("after the churn: the watcher still reports changes after %v", settleWithin)
}

// settle fails the case if anything of a churn lasts. The churn has ended, and
// the watcher was armed on dirs while it ran. Now no Verify may fail, every
// directory must be held, and every file in them must have its descriptor and be
// reported when it is rewritten.
//
// It waits before each Verify, because a listing that started during the churn can
// still fail, and only the Verify after that makes up for it.
func (s *stress) settle(dirs []string) {
	s.t.Helper()
	s.hear()
	for range settleRounds {
		s.beats <- s.n
		s.rest()
		s.verify()
	}
	s.beats <- s.n
	s.rest() // the last Verify can have found something new too

	var files []string
	for _, dir := range dirs {
		if !s.w.Holds(dir) {
			s.t.Fatalf("after the churn: %s is not held", dir)
		}
		list, err := os.ReadDir(dir)
		if err != nil {
			s.t.Fatal(err)
		}
		for _, e := range list {
			if e.Type().IsRegular() {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
	}
	requireDescriptors(s.t, "after the churn", identify(s.t, slices.Concat(dirs, files)...), 1)

	s.beats <- s.n
	unseen := map[string]bool{}
	for _, path := range files {
		unseen[path] = true
		if err := os.WriteFile(path, []byte("after"), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	late := time.NewTimer(settleWithin)
	defer late.Stop()
	for len(unseen) > 0 {
		select {
		case ev, ok := <-s.w.Events():
			if !ok || ev.Err != nil {
				s.t.Fatalf("after the churn: the events ended or failed: %+v", ev)
			}
			for _, path := range ev.Paths {
				delete(unseen, path)
			}
		case <-late.C:
			s.t.Fatalf("after the churn: %d of %d files were rewritten and not reported: %v",
				len(unseen), len(files), slices.Sorted(maps.Keys(unseen)))
		}
	}
	s.beats <- s.n
}

func stressDir(path string) model.WatchTarget {
	return model.WatchTarget{Path: path, Dir: true, Kind: model.TargetJobDir}
}

// jitter spins for up to 145 microseconds, another time in each cycle, so that
// what follows meets the watcher at every point of its work.
func (s *stress) jitter() {
	for from := time.Now(); time.Since(from) < time.Duration(s.n%30)*5*time.Microsecond; {
	}
}

// watchAndEnd arms a new directory, creates a file in it, and ends the watch
// while the watcher is busy with that file.
func (s *stress) watchAndEnd(begin, end func()) {
	dir := filepath.Join(s.root, fmt.Sprint(s.n))
	names := make([]string, 12)
	for i := range names {
		names[i] = fmt.Sprintf("%d.json", i)
	}
	paths := recordsIn(s.t, dir, names...)
	begin()
	s.arm(stressDir(dir))
	created := filepath.Join(dir, "new.json")
	if err := os.WriteFile(created, []byte("x"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.jitter()
	end()
	s.files = append(s.files, identify(s.t, append(paths, created)...)...)
	if err := os.RemoveAll(dir); err != nil {
		s.t.Fatal(err)
	}
}

func stressStop(s *stress, d time.Duration) {
	s.cycles(d, func() { s.watchAndEnd(s.begin, func() { s.w.Stop() }) })
}

func stressRelease(s *stress, d time.Duration) {
	s.begin()
	s.cycles(d, func() { s.watchAndEnd(func() {}, func() { s.w.Release(nil) }) })
}

// stressReplace puts a new file in the place of a watched one.
func stressReplace(s *stress, d time.Duration) {
	path, next := filepath.Join(s.root, "s.jsonl"), filepath.Join(s.root, "next")
	put := func() {
		if err := os.WriteFile(next, []byte("x"), 0o600); err != nil {
			s.t.Fatal(err)
		}
		s.files = append(s.files, identify(s.t, next)...)
		renameTo(s.t, next, path)
	}
	put()
	s.begin()
	s.arm(model.WatchTarget{Path: path, Kind: model.TargetTranscript})
	s.cycles(d, func() {
		put()
		s.jitter()
		s.verify()
		if !s.w.Holds(path) {
			s.t.Fatalf("cycle %d: the replaced file is no longer held", s.n)
		}
	})
}

// churnNames are the names in each directory that a churn changes. Each can be a
// file, a link or nothing. keptName is a file it leaves alone.
var churnNames = []string{"0", "1", "2", "3", "4", "5", "6", "7"}

const keptName = "kept.json"

// stressChurn arms and releases directories while another goroutine changes
// what is in them, and what the links in them lead to. At the end it holds all of
// them, so that settle finds each as the churn left it.
func stressChurn(s *stress, d time.Duration) {
	elsewhere := filepath.Join(s.root, "elsewhere.jsonl")
	if err := os.WriteFile(elsewhere, []byte("x"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.files = identify(s.t, elsewhere)
	var dirs []string
	var all []model.WatchTarget
	for i := range 4 {
		made := recordsIn(s.t, filepath.Join(s.root, fmt.Sprint("d", i)), keptName)
		s.files = append(s.files, identify(s.t, made...)...)
		dirs = append(dirs, made[0])
		all = append(all, stressDir(made[0]))
	}
	s.begin()

	got := besideChurn(dirs, elsewhere, func() {
		s.cycles(d, func() {
			var want []model.WatchTarget
			for i, target := range all {
				if s.n>>i&1 == 0 {
					want = append(want, target)
				}
			}
			s.w.Release(want)
			s.verifyBesideChurn()
			s.arm(want...)
			if s.n%100 == 99 {
				s.w.Stop()
				s.begin()
			}
		})
		s.arm(all...)
		s.verifyBesideChurn()
	})
	s.files = append(s.files, got.files...)
	if got.err != nil {
		s.t.Fatalf("changing the files: %v", got.err)
	}
	s.say("%d file operations beside the cycles", got.ops)
	s.say("%d passing EINVAL from Verify", s.passed)
	if got.ops < minCycles {
		s.t.Fatalf("only %d file operations, want %d at least", got.ops, minCycles)
	}
	s.settle(dirs)
}

// churned is what a churn did: the files it made, and the error that ended it.
type churned struct {
	ops   int
	files []watchedFile
	err   error
}

// besideChurn runs f while a churn changes the files. The churn has ended when
// besideChurn does, also when f ends the test: nothing may change the files
// while the test's directory is removed.
func besideChurn(dirs []string, elsewhere string, f func()) (got churned) {
	stop, ended := make(chan struct{}), make(chan churned, 1)
	go func() { ended <- churn(dirs, elsewhere, stop) }()
	defer func() {
		close(stop)
		got = <-ended
	}()
	f()
	return got
}

// churn writes, removes, replaces and links files in dirs until stop is closed.
// Some links lead to elsewhere, which is renamed away and back, and deleted and
// made again. The others lead to a path that is never there.
//
// It is not on the test's goroutine, so it returns its error.
func churn(dirs []string, elsewhere string, stop <-chan struct{}) (did churned) {
	away, nowhere := elsewhere+".away", elsewhere+".nowhere"
	r := rand.New(rand.NewSource(1))
	put := func(path string) error {
		// A write through a link that leads nowhere would make the file it names.
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			return err
		}
		did.files = append(did.files, watchedFile{path: path, id: fileID{dev: st.Dev, ino: st.Ino}})
		return nil
	}
	remove := func(path string) error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	link := func(to, path string) error {
		if err := remove(path); err != nil {
			return err
		}
		return os.Symlink(to, path)
	}
	for ; ; did.ops++ {
		select {
		case <-stop:
			return did
		default:
		}
		path := filepath.Join(dirs[r.Intn(len(dirs))], churnNames[r.Intn(len(churnNames))])
		switch r.Intn(8) {
		case 0, 1:
			did.err = put(path)
		case 2:
			did.err = remove(path)
		case 3:
			if did.err = put(path + ".tmp"); did.err == nil {
				did.err = os.Rename(path+".tmp", path)
			}
		case 4:
			did.err = link(elsewhere, path)
		case 5:
			did.err = link(nowhere, path)
		case 6: // back, else away
			did.err = os.Rename(away, elsewhere)
			if errors.Is(did.err, fs.ErrNotExist) {
				did.err = os.Rename(elsewhere, away)
			}
			if errors.Is(did.err, fs.ErrNotExist) { // case 7 deleted it
				did.err = put(elsewhere)
			}
		case 7: // delete, else make
			did.err = os.Remove(elsewhere)
			if errors.Is(did.err, fs.ErrNotExist) {
				did.err = put(elsewhere)
			}
		}
		if did.err != nil {
			return did
		}
	}
}
