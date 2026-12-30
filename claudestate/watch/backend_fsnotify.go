//go:build !darwin

package watch

import "github.com/fsnotify/fsnotify"

// backend is fsnotify's watcher as it is. On linux that is inotify: one watch on
// a directory also reports its files, and a watch holds no descriptor. darwin
// has its own backend because in fsnotify's kqueue one two goroutines open,
// register and close the same descriptors.
type backend = fsnotify.Watcher

func newBackend() (*backend, error) { return fsnotify.NewWatcher() }

// retryScans has nothing to do here. The watch on a directory covers its files,
// so there is no list of them that can be out of date.
func retryScans(*backend) []failedPath { return nil }
