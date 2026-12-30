package watch

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/MadAppGang/magmux/claudestate/model"
	"github.com/MadAppGang/magmux/claudestate/ports"
)

// DefaultWindow is the coalescing window (D8): 50 ms for both hosts.
//
// Measured, not chosen: a session was observed rewriting its record twice,
// thirteen seconds apart, and those are two genuine changes the window must
// NOT merge, while one rewrite that the kernel reports as several events must
// produce one wake-up. 50 ms is far below the former and above the latter.
// (tt's 250 ms rests on arithmetic that is wrong; ADR-D8.)
const DefaultWindow = 50 * time.Millisecond

// DefaultBuffer is the Events buffer.
const DefaultBuffer = 64

// closeDrainWait bounds the teardown, on the Clock: the backend's Close and the
// drain together. They normally finish in microseconds. The bound exists so
// that a backend waiting for a file system that does not answer, or a future
// fsnotify that never closes its channel, costs a pause and not a hung Stop.
const closeDrainWait = 2 * time.Second

// Config is how a watcher is built. It is copied by value into the watcher.
type Config struct {
	Clock  ports.Clock   // required: the coalescer and closeAndDrain's bound use it
	Window time.Duration // 0 => DefaultWindow
	Budget Budget        // zero => RuntimeBudget()
	Buffer int           // 0 => DefaultBuffer
	// Never lists absolute directories no directory target may equal or lie
	// under: the projects tree, whose directories are never armed (C11, D15).
	// The watcher knows no Claude layout, so the coordinator names the tree.
	Never []string
}

// Event is one coalesced report: something under these paths changed.
type Event struct {
	Paths   []string // absolute, de-duplicated, in arrival order
	Dropped int      // Events lost since the previous delivered Event (FR18.6)
	Err     error    // a backend error; the coordinator turns it into a ScopeWatch Problem
}

// Degradation is why a wave did not get everything it asked for.
type Degradation uint8

const (
	DegradedNone Degradation = iota
	DegradedFileCap
	DegradedJobDirCap
	DegradedJobTranscriptCap
	DegradedBudget
	DegradedUnavailable
	DegradedNotConverged
)

var degradationNames = []string{
	"none", "file-cap", "job-dir-cap", "job-transcript-cap", "budget", "unavailable", "not-converged",
}

func (d Degradation) String() string {
	if int(d) >= len(degradationNames) {
		return fmt.Sprintf("Degradation(%d)", d)
	}
	return degradationNames[d]
}

// ArmReport is what one Arm, Verify or Release did.
//
// The ON-DEMAND signal: when the spine alone exceeds the claim, Arm arms
// nothing new, reports DegradedBudget, and puts the spine targets in Over.
// A spine target in Over means "degrade to on-demand" (D15); a spine target
// is never shed one by one and never appears in Shed.
type ArmReport struct {
	Armed, Held, Released int
	// Cost is the claim now, each held target once: darwin descriptors (a
	// directory is 1 + its entries, a file 1), linux watches. A file that two
	// targets reach counts for both, and darwin opens it for both.
	Cost int
	// Over: refused by the budget or a ceiling at Arm, in shedding order.
	// Granted as Pull for this cycle; offered to Arm again next cycle.
	Over []model.WatchTarget
	// Shed: held, found over budget by Verify. Still armed for this cycle's
	// read; the cycle's Release must not keep them.
	Shed     []model.WatchTarget
	Failed   []model.Problem // ScopeWatch: ProblemWatchArm, ProblemWatchLimit
	Degraded []Degradation
}

func (r *ArmReport) degrade(d Degradation) {
	if !slices.Contains(r.Degraded, d) {
		r.Degraded = append(r.Degraded, d)
	}
}

// Watcher is one backend and the held set behind it. The backend is this
// package's own on darwin and fsnotify elsewhere.
type Watcher struct {
	cfg    Config
	claim  int
	fsw    *backend
	events chan Event
	stop   chan struct{}
	done   chan struct{}

	// The coordinator's alone (Arm, Verify, Release).
	held map[string]held
	// add and remove are fsw.Add and fsw.Remove; a package test replaces
	// them to inject EMFILE and ENOSPC.
	add, remove func(string) error
	// stat is identityOf; a package test replaces it to report a REUSED inode
	// number, which the darwin test host never hands out but Linux does.
	stat func(string) (identity, fs.FileInfo, error)
}

type held struct {
	t    model.WatchTarget
	id   identity
	cost int
}

// Start creates the backend and its event loop. It arms nothing:
// the coordinator's first Arm does. The caller must Stop the result.
func Start(cfg Config) (*Watcher, error) {
	if cfg.Clock == nil {
		return nil, errors.New("watch: Config.Clock is required")
	}
	if cfg.Window <= 0 {
		cfg.Window = DefaultWindow
	}
	if cfg.Buffer <= 0 {
		cfg.Buffer = DefaultBuffer
	}
	if cfg.Budget == (Budget{}) {
		b, err := RuntimeBudget()
		if err != nil {
			return nil, err
		}
		cfg.Budget = b
	}
	fsw, err := newBackend()
	if err != nil {
		if errors.Is(err, syscall.EMFILE) {
			return nil, fmt.Errorf("watch: %s: %w", limitEMFILE, err)
		}
		return nil, fmt.Errorf("watch: %w", err)
	}
	w := &Watcher{
		cfg:    cfg,
		claim:  claimOf(cfg.Budget),
		fsw:    fsw,
		events: make(chan Event, cfg.Buffer),
		stop:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		held:   map[string]held{},
		add:    fsw.Add,
		remove: fsw.Remove,
		stat:   identityOf,
	}
	go w.loop()
	return w, nil
}

// Budget is what this watcher was given (or what RuntimeBudget computed).
func (w *Watcher) Budget() Budget { return w.cfg.Budget }

// Holds reports whether path is held NOW: armed by the last Arm that admitted
// it, and kept by every Verify since. A target whose identity changed and
// whose re-arm failed is no longer held, and neither is anything once the
// watcher has stopped. This, not an earlier Arm's report, is what a read
// "under a watch" may rely on. Caller's goroutine only, like Arm and Verify.
//
// On darwin a held directory can have an entry that is not watched. If that is a
// failure, the next Verify tries it again and its Failed names the directory and
// the first such entry. It is none, for example, for a pipe, a socket, a file that
// may not be read, or a link that leads nowhere.
func (w *Watcher) Holds(path string) bool {
	if w.stopped() {
		return false
	}
	_, ok := w.held[path]
	return ok
}

// Events yields coalesced reports. It is closed when the watcher stops.
func (w *Watcher) Events() <-chan Event { return w.events }

// Stop shuts the watcher down and waits for its loop. Every descriptor is then
// closed, unless closeDrainWait ended the wait (see closeAndDrain). Idempotent,
// and safe from any goroutine. Stopping is a signal rather than a close, because a
// second close panics and guarding it needs a sync.Once (G5).
func (w *Watcher) Stop() {
	select {
	case w.stop <- struct{}{}:
	case <-w.done:
	}
	<-w.done
}

// Stopped reports, without blocking, whether the loop has ended — by Stop, or
// because the backend ended under it. A stopped watcher holds
// nothing and never starts again, so its owner must stop reading "under a
// watch" and pull instead (review r3 #1). Safe from any goroutine: it is a
// receive on a closed-or-open channel.
func (w *Watcher) Stopped() bool { return w.stopped() }

func (w *Watcher) stopped() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// armPriority is the order Arm admits targets in: the spine first, because a
// lost spine makes a whole family undiscoverable; then job directories (the
// only watch that sees a job record appear), job transcripts, and interactive
// transcripts last. Shedding is the reverse (D15).
func armPriority(k model.TargetKind) int {
	switch k {
	case model.TargetSpine:
		return 0
	case model.TargetJobDir:
		return 1
	case model.TargetJobTranscript:
		return 2
	default:
		return 3
	}
}

// sortForArm orders targets by priority, then path.
func sortForArm(ts []model.WatchTarget) {
	slices.SortStableFunc(ts, func(a, b model.WatchTarget) int {
		if c := armPriority(a.Kind) - armPriority(b.Kind); c != 0 {
			return c
		}
		return compareStrings(a.Path, b.Path)
	})
}

// sortForShed is shedding order: interactive transcripts, then job
// transcripts, then job directories, then the spine; within a kind the last
// admitted goes first.
func sortForShed(ts []model.WatchTarget) {
	slices.SortStableFunc(ts, func(a, b model.WatchTarget) int {
		if c := armPriority(b.Kind) - armPriority(a.Kind); c != 0 {
			return c
		}
		return compareStrings(b.Path, a.Path)
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// refusal says why a target may never be armed, or "".
func (w *Watcher) refusal(t model.WatchTarget) string {
	switch {
	case t.Path == "" || !filepath.IsAbs(t.Path):
		return "a watch target must be an absolute path"
	case t.Kind == model.TargetUnknown || t.Kind > model.TargetJobTranscript:
		return "a watch target must have a known kind"
	case t.Dir && t.Kind != model.TargetSpine && t.Kind != model.TargetJobDir:
		return "only the spine and job directories are armed as directories; a transcript is armed as a FILE (C11)"
	case t.Dir && w.underNever(t.Path):
		return "a directory of the projects tree is never armed (C11, D15)"
	}
	return ""
}

// failedPath is a held target whose files could not all be watched, and why.
type failedPath struct {
	path string
	err  error
}

func watchProblem(kind model.ProblemKind, path, detail string) model.Problem {
	return model.Problem{Scope: model.ScopeWatch, Kind: kind, Path: path, Detail: detail}
}

// armProblem maps an Add failure: EMFILE and ENOSPC name the limit.
func armProblem(path string, err error) model.Problem {
	switch {
	case errors.Is(err, syscall.EMFILE):
		return watchProblem(model.ProblemWatchLimit, path, limitEMFILE+": "+err.Error())
	case errors.Is(err, syscall.ENOSPC):
		return watchProblem(model.ProblemWatchLimit, path, limitENOSPC+": "+err.Error())
	}
	return watchProblem(model.ProblemWatchArm, path, err.Error())
}

func (w *Watcher) unavailable() ArmReport {
	return ArmReport{
		Degraded: []Degradation{DegradedUnavailable},
		Failed:   []model.Problem{watchProblem(model.ProblemWatchArm, "", "the watcher has stopped")},
	}
}

// recount re-lists every held directory and returns the claim now.
func (w *Watcher) recount() int {
	total := 0
	for p, h := range w.held {
		h.cost = targetCost(h.t)
		w.held[p] = h
		total += h.cost
	}
	return total
}

// arm adds one target, recording the identity it had across the Add.
func (w *Watcher) arm(t model.WatchTarget, cost int) *model.Problem {
	before, fi, err := w.stat(t.Path)
	if err != nil {
		p := armProblem(t.Path, err)
		return &p
	}
	if fi.IsDir() != t.Dir {
		p := watchProblem(model.ProblemWatchArm, t.Path, fmt.Sprintf("the target says Dir=%v but the path is %s", t.Dir, fi.Mode().Type()))
		return &p
	}
	if err := w.add(t.Path); err != nil {
		p := armProblem(t.Path, err)
		return &p
	}
	after, _, err := w.stat(t.Path)
	if err != nil || after != before {
		// Replaced between the stat and the Add: record no identity, so the
		// next Verify re-arms it before it is read.
		after = identity{}
	}
	w.held[t.Path] = held{t: t, id: after, cost: cost}
	return nil
}

// drop releases one held target. Its error is deliberately ignored. On linux
// the expected one is ErrNonExistentWatch: a watch ends by itself when its path
// is removed or renamed, and it holds no descriptor. On darwin the only error
// is that the backend has ended, which closed every descriptor. Either way the
// target is no longer held, which is the only fact the protocol needs.
func (w *Watcher) drop(path string) {
	_ = w.remove(path)
	delete(w.held, path)
}

// Arm arms targets, within budget. It ARMS ONLY: nothing held is released or
// re-opened here unless its identity changed. A held target with the same
// identity counts in Held and costs nothing again.
//
// On darwin a directory is armed although one of its entries cannot be looked at.
// Failed does not say so, because a path in it is not held. The next Verify tries
// again, and its Failed says what is still wrong. When the process or the system
// has run out of descriptors, the directory is not armed.
func (w *Watcher) Arm(targets []model.WatchTarget) ArmReport {
	if w.stopped() {
		return w.unavailable()
	}
	var rep ArmReport

	// De-duplicate by path; refuse what may never be armed.
	seen := map[string]bool{}
	var want []model.WatchTarget
	for _, t := range targets {
		if seen[t.Path] {
			continue
		}
		seen[t.Path] = true
		if why := w.refusal(t); why != "" {
			rep.Failed = append(rep.Failed, watchProblem(model.ProblemWatchArm, t.Path, why))
			continue
		}
		want = append(want, t)
	}
	sortForArm(want)

	cost := w.recount()

	// The spine is admitted whole or not at all: if it does not fit, the
	// watcher degrades to on-demand and arms nothing new.
	spineCost := 0
	for _, h := range w.held {
		if h.t.Kind == model.TargetSpine {
			spineCost += h.cost
		}
	}
	for _, t := range want {
		if _, ok := w.held[t.Path]; !ok && t.Kind == model.TargetSpine {
			spineCost += targetCost(t)
		}
	}
	onDemand := w.claim > 0 && spineCost > w.claim

	count := map[model.TargetKind]int{}
	for _, h := range w.held {
		count[h.t.Kind]++
	}

	for _, t := range want {
		if h, ok := w.held[t.Path]; ok {
			id, _, err := w.stat(t.Path)
			if err == nil && id.ok && id == h.id {
				rep.Held++
				continue
			}
			// The path's identity changed under the watch: close, then
			// open, in that order.
			w.drop(t.Path)
			cost -= h.cost
			count[h.t.Kind]--
			if p := w.arm(t, h.cost); p != nil {
				rep.Failed = append(rep.Failed, *p)
				continue
			}
			cost += h.cost
			count[t.Kind]++
			rep.Armed++
			continue
		}
		if onDemand {
			rep.Over = append(rep.Over, t)
			continue
		}
		if d, capped := w.capped(t.Kind, count); capped {
			rep.Over = append(rep.Over, t)
			rep.degrade(d)
			continue
		}
		c := targetCost(t)
		if w.claim > 0 && cost+c > w.claim {
			rep.Over = append(rep.Over, t)
			rep.degrade(DegradedBudget)
			continue
		}
		if p := w.arm(t, c); p != nil {
			rep.Failed = append(rep.Failed, *p)
			continue
		}
		cost += c
		count[t.Kind]++
		rep.Armed++
	}
	if onDemand {
		rep.degrade(DegradedBudget)
	}
	sortForShed(rep.Over)
	rep.Cost = cost
	return rep
}

// capped applies tt's ceilings. Files bounds every armed transcript.
func (w *Watcher) capped(k model.TargetKind, count map[model.TargetKind]int) (Degradation, bool) {
	b := w.cfg.Budget
	switch k {
	case model.TargetJobDir:
		if b.JobDirs > 0 && count[k] >= b.JobDirs {
			return DegradedJobDirCap, true
		}
	case model.TargetJobTranscript:
		if b.JobTranscripts > 0 && count[k] >= b.JobTranscripts {
			return DegradedJobTranscriptCap, true
		}
		fallthrough
	case model.TargetTranscript:
		if b.Files > 0 && count[model.TargetTranscript]+count[model.TargetJobTranscript] >= b.Files {
			return DegradedFileCap, true
		}
	}
	return DegradedNone, false
}

// Verify compares each held target's identity with what its path names now,
// re-arms a replaced target, drops a vanished one, and recounts the budget.
// It runs BEFORE the read the targets cover.
//
// A held directory whose files could not all be watched is tried again, and
// Verify waits for that. An Event names the directory if anything new was found.
// If it fails, the target stays held and Failed says why, for as long as it lasts.
//
// On darwin a link in a held directory that led nowhere is followed again, and
// Verify does not wait for that. The look starts after this call, also when an
// earlier one is still running. One that waits for a file system holds up only the
// other links that led nowhere. When a link leads to a file now, that file is
// watched and an Event names the directory, because the file can have been written
// before. Watching it can wait for the file system like a listing, and then
// everything here waits. If the file cannot be watched, an Event names the
// directory once, and the next Verify tries it again, as above. A link that still
// leads nowhere is no failure.
//
// An overrun puts held targets into Shed, in shedding order, until the rest
// fits. Shed targets stay armed for this cycle's read (they were armed before
// it); the cycle's Release must not keep them. The spine is never shed: if it
// alone exceeds the claim, Verify reports DegradedBudget and the next Arm
// degrades to on-demand.
func (w *Watcher) Verify() ArmReport {
	if w.stopped() {
		return w.unavailable()
	}
	var rep ArmReport
	paths := make([]string, 0, len(w.held))
	for p := range w.held {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		h := w.held[p]
		id, _, err := w.stat(p)
		switch {
		case err != nil:
			w.drop(p)
			rep.Released++
			rep.Failed = append(rep.Failed, armProblem(p, err))
		case !id.ok || id != h.id:
			w.drop(p)
			if prob := w.arm(h.t, h.cost); prob != nil {
				rep.Released++
				rep.Failed = append(rep.Failed, *prob)
				continue
			}
			rep.Armed++
		default:
			rep.Held++
		}
	}
	// After the loop, because a target armed again has just been listed and its
	// links followed.
	for _, f := range retryScans(w.fsw) {
		rep.Failed = append(rep.Failed, armProblem(f.path, f.err))
	}

	cost := w.recount()
	if w.claim > 0 && cost > w.claim {
		var candidates []model.WatchTarget
		for _, h := range w.held {
			if h.t.Kind != model.TargetSpine {
				candidates = append(candidates, h.t)
			}
		}
		sortForShed(candidates)
		for _, t := range candidates {
			if cost <= w.claim {
				break
			}
			rep.Shed = append(rep.Shed, t)
			cost -= w.held[t.Path].cost
		}
		rep.degrade(DegradedBudget)
	}
	rep.Cost = w.recount()
	return rep
}

// Release releases every held target not in keep. It arms nothing, not even
// a replacement for a kept target whose identity changed: that re-arm is the
// next cycle's Verify, before that cycle's read. A stopped watcher holds
// nothing, so there it only forgets every target.
func (w *Watcher) Release(keep []model.WatchTarget) ArmReport {
	var rep ArmReport
	if w.stopped() {
		rep.Released = len(w.held)
		rep.degrade(DegradedUnavailable)
		clear(w.held)
		return rep
	}
	want := map[string]bool{}
	for _, t := range keep {
		want[t.Path] = true
	}
	for p := range w.held {
		if want[p] {
			continue
		}
		w.drop(p)
		rep.Released++
	}
	for _, h := range w.held {
		rep.Cost += h.cost
	}
	rep.Held = len(w.held)
	if w.stopped() {
		rep.degrade(DegradedUnavailable)
	}
	return rep
}

// closeAndDrain closes the backend and DRAINS its channels until Close has
// returned and the events channel is closed, bounded by closeDrainWait on the
// Clock.
//
// The channel closes when the backend's reader ends, so after that no goroutine
// of the backend is left. The drain releases no watched file on any system:
// that is Close's work (G12). So it waits for both.
//
// Close runs on its own goroutine because it can block. On darwin it waits for
// the goroutine that owns the descriptors, and an open or a listing on a file
// system that does not answer holds that one up. When the bound ends the wait,
// this is given up: the descriptors, the backend's goroutines and the one
// started here are still there when Stop returns. They go as soon as the file
// system answers, because the owner then finds the request to end and closes
// everything itself.
//
// It is written over channels, not the backend, so the bound can be tested
// against a channel that never closes.
func closeAndDrain[E any](closeFn func() error, events <-chan E, errs <-chan error, clock ports.Clock) {
	bound := clock.NewTimer(closeDrainWait)
	defer bound.Stop()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_ = closeFn()
	}()
	// A channel that has closed is set to nil, whose case is never chosen.
	for closing := returned; events != nil || closing != nil; {
		select {
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case _, ok := <-errs:
			if !ok {
				errs = nil
			}
		case <-closing:
			closing = nil
		case <-bound.C():
			return
		}
	}
}

// loop owns the backend's channels, the pending set and the one window timer.
// Every send to Events is non-blocking: a loop that blocked on a consumer
// would stop draining the backend, and a watcher that stops draining its
// backend goes silent with no error anywhere.
//
// A loss is never silent either. An Event that does not fit is counted, and
// the count rides on the next Event that does; while it is outstanding the
// loop also OFFERS a bare Event{Dropped: n} on a send case of its own select,
// so the count is delivered the moment the consumer frees a slot even when no
// further change ever comes. Burst-then-quiet is exactly how a session
// finishes, and a count that waited for the next write would wait forever.
// The offer is a select case, not a send, so the loop still never blocks.
func (w *Watcher) loop() {
	defer close(w.done)
	defer close(w.events)
	defer closeAndDrain(w.fsw.Close, w.fsw.Events, w.fsw.Errors, w.cfg.Clock)

	var (
		timer   ports.Timer
		timerC  <-chan time.Time
		pending []string
		inSet   = map[string]bool{}
		dropped int
	)
	disarm := func() {
		if timer != nil {
			timer.Stop()
			timer, timerC = nil, nil
		}
	}
	publish := func(ev Event) {
		ev.Dropped = dropped
		select {
		case w.events <- ev:
			dropped = 0
		default:
			dropped++
		}
	}

	for {
		// report is Events while a loss is outstanding, else nil: a nil
		// channel's case is never chosen.
		var report chan<- Event
		if dropped > 0 {
			report = w.events
		}
		select {
		case <-w.stop:
			disarm()
			return

		case report <- Event{Dropped: dropped}:
			dropped = 0

		case ev, ok := <-w.fsw.Events:
			if !ok {
				disarm()
				publish(Event{Err: errors.New("watch: the backend's event channel closed unexpectedly")})
				return
			}
			name := filepath.Clean(ev.Name)
			if !inSet[name] {
				inSet[name] = true
				pending = append(pending, name)
			}
			// ONE timer for the whole window: the consumer rebuilds one
			// document, so a burst across three files wants one wake-up.
			if timer == nil {
				timer = w.cfg.Clock.NewTimer(w.cfg.Window)
				timerC = timer.C()
			}

		case err, ok := <-w.fsw.Errors:
			if !ok {
				disarm()
				publish(Event{Err: errors.New("watch: the backend's error channel closed unexpectedly")})
				return
			}
			publish(Event{Err: fmt.Errorf("watch: %w", err)})

		case <-timerC:
			// One-shot: finished with. The next event arms a fresh one.
			timer.Stop()
			timer, timerC = nil, nil
			publish(Event{Paths: pending})
			pending, inSet = nil, map[string]bool{}
		}
	}
}

// underNever reports a path equal to or inside one of Config.Never.
func (w *Watcher) underNever(p string) bool {
	p = filepath.Clean(p)
	for _, n := range w.cfg.Never {
		n = filepath.Clean(n)
		if p == n || strings.HasPrefix(p, n+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
