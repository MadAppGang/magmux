// Package watch is the library's file-change source: a backend behind tt's
// watch protocol (arm / verify / release), the D8 coalescing window, and the
// D15 budget recounted on every wave. The backend is fsnotify, except on
// darwin, where it is this package's own (backend_darwin.go says why). This is
// the ONLY importer of fsnotify in the module, and no file of it that builds
// on darwin is one (guard G10; tests may import it).
//
// # The protocol, and who drives it
//
// The coordinator calls three methods, in this order, every cycle:
//
//   - [Watcher.Arm] arms targets and ARMS ONLY: it never releases. It is
//     idempotent over held targets, so the growing supersets of an arm wave
//     cost nothing for what is already held, and a held target is never
//     closed and reopened (that would discard whatever the kernel had queued
//     on it).
//   - [Watcher.Verify] compares each held target's (dev, ino, file type)
//     with what the path names now (the type because Linux reuses inode
//     numbers; see identity), re-arms a replaced one BEFORE the cycle reads
//     it, and recounts the budget. An overrun goes into ArmReport.Shed.
//   - [Watcher.Release] is the single releasing call, after publish. It
//     releases everything not kept and arms nothing.
//
// Arm, Verify and Release are called from ONE goroutine, the coordinator's,
// and the held set is that goroutine's alone. The event loop is a second
// goroutine that receives from the backend's channels and owns the coalescing
// state and its one timer. The two share nothing but the backend, whose methods
// may be called from any goroutine. On darwin those methods send the work to a
// third goroutine, which owns every descriptor. So there is no lock here (G5).
//
// # What is never armed
//
// A projects directory, a project directory and a subagents directory are
// never Added (C11, D15): watching them costs a descriptor per transcript on
// darwin. Transcripts are armed one by one, as FILES. A directory target is
// accepted only as the spine or a job directory.
//
// # The claim this package rests on
//
// A directory target must report a file inside it that is rewritten in place,
// because the registry records are rewritten IN PLACE. inotify does that for
// one watch on the directory. A kqueue watch on a directory does not, so the
// darwin backend opens a descriptor on every entry.
// TestAnInPlaceRewriteOfARecordInTheArmedSpineIsOneEvent holds the claim on
// every system, and fsnotify_regression_test.go (G11) holds it for fsnotify
// itself. If either ever fails, this package is wrong, not the test.
package watch
