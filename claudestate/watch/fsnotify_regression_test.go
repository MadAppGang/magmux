package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// G11 (architecture §6). Moved from internal/obs/fswatch with the watcher.
//
// TestFsnotifySeesInPlaceWrites pins the one behaviour this package needs from
// its one third-party dependency.
//
// # What it pins
//
// Watch a DIRECTORY. Rewrite a file already inside it, in place, with
// O_WRONLY|O_TRUNC. A WRITE event must arrive.
//
// # Where this package depends on it
//
// On linux, where fsnotify is the backend. There inotify reports a write to a
// file through the watch on its directory.
//
// On darwin the backend is this package's own (backend_darwin.go), and
// TestAnInPlaceRewriteOfARecordInTheArmedSpineIsOneEvent holds the same claim
// for it. This test still runs there and checks fsnotify alone. It is not
// obvious on darwin: a kqueue watch on a directory does NOT fire when a child
// file's contents change, only when a name is added, removed or renamed.
// fsnotify compensates by opening a descriptor on every entry of a watched
// directory. Its own comment says it does this "to mimic inotify"; nothing in
// its documented API promises it.
//
// This matters because the records being watched are rewritten IN PLACE rather
// than replaced by a rename — measured three independent ways, including the
// writing tool's own "in place" publish discipline and a captured before/after
// pair with three rewrites, three in place, none renamed. So an event for a
// new name is not enough: the event this subsystem cares about is the write to
// a file that is already there.
//
// # What happens if it is ever wrong
//
// A watcher built on it goes SILENT. Not slow, not noisy — silent, with no
// error anywhere, and every session's state frozen at whatever it was when
// magmux started. That is indistinguishable from a quiet machine, which is the
// worst shape a failure can take: the feature reports nothing and looks correct
// doing it.
//
// So this test exists to fail loudly on the day a future fsnotify stops
// reporting those writes. It must not be weakened into "some event arrived": an
// event naming the DIRECTORY says nothing about the record, and accepting it
// would make the test pass in the one case it is written to catch.
func TestFsnotifySeesInPlaceWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record.json")

	// The file must exist BEFORE the watch is added. That is the whole point:
	// the compensating behaviour is a descriptor opened on each entry found at
	// Add time, and a file created afterwards would prove something else.
	if err := os.WriteFile(path, []byte(`{"status":"before"}`), 0o600); err != nil {
		t.Fatalf("writing the record: %v", err)
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer w.Close()

	// The DIRECTORY, not the file. Watching each file individually is the
	// design this replaces; if the directory watch does not work, that design
	// comes back.
	if err := w.Add(dir); err != nil {
		t.Fatalf("Add(%s): %v", dir, err)
	}

	// Rewrite in place, which is the exact shape the real writer uses: open
	// the existing file for writing, truncate it, write the new content. No
	// temporary file, no rename, so the directory entry never changes.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("reopening the record: %v", err)
	}
	if _, err := f.WriteString(`{"status":"after"}`); err != nil {
		f.Close()
		t.Fatalf("rewriting the record: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("closing the record: %v", err)
	}

	deadline := time.After(2 * time.Second)
	var seen []string
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				t.Fatalf("the event channel closed before a write arrived; saw %v", seen)
			}
			seen = append(seen, ev.String())
			if ev.Has(fsnotify.Write) && filepath.Base(ev.Name) == filepath.Base(path) {
				return
			}
		case err, ok := <-w.Errors:
			if !ok {
				t.Fatalf("the error channel closed before a write arrived; saw %v", seen)
			}
			t.Fatalf("watcher error: %v; saw %v", err, seen)
		case <-deadline:
			t.Fatalf("no WRITE event naming %s within 2s.\n"+
				"Events seen: %v\n"+
				"fsnotify %s no longer watches the individual entries of a watched "+
				"directory, so an in-place rewrite is now invisible on this platform. "+
				"The watcher this subsystem is built on would be silent, with no error. "+
				"Do not relax this test: either pin the previous fsnotify, or watch "+
				"each record file directly.",
				filepath.Base(path), seen, fsnotifyVersion)
		}
	}
}

// fsnotifyVersion is the version this test was measured against. It names the
// version in the failure message above, where that is the difference between a
// diagnosable failure and a puzzle, and internal/audit's dependency pin (G10)
// reads it from this file and requires go.mod to agree, so the module cannot be
// bumped without this test being re-run against the new version.
const fsnotifyVersion = "v1.9.0"
