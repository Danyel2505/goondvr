package channel

import (
	"io/fs"
	"path/filepath"
	"sync"
)

// The total size of a channel's recordings is found by walking the recordings
// folder. When the program starts, every channel asks for it at once, and each used
// to walk the whole folder on its own: with a few hundred channels and a few
// thousand recordings that is hundreds of walks (on Windows, tens of thousands of
// directory reads each) in the first seconds.
//
// dirFiles lets those requests share the walks. A request is always answered by a
// walk that STARTED after it was made (so a file written just before asking is
// counted): the requests that arrive while a walk is running wait for the next
// one, and all of them share it. A burst of 300 requests is two walks.

// The walk keeps the directory entries and the sizes are read only for the files of
// the channel that asks: on Linux and macOS that is one stat each (most of the
// files in the folder belong to other channels), on Windows it costs nothing.
type dirWalk struct {
	done  chan struct{}
	files []fs.DirEntry
}

type dirWalker struct {
	mu   sync.Mutex
	cur  *dirWalk // running
	next *dirWalk // waiting for cur to end; shared by everyone who asked meanwhile
}

var (
	walkersMu sync.Mutex
	walkers   = map[string]*dirWalker{}

	walkDir = filepath.WalkDir // tests count the walks
)

// dirFiles returns the files under dir (recursively), as of a moment after the call.
func dirFiles(dir string) []fs.DirEntry {
	walkersMu.Lock()
	w := walkers[dir]
	if w == nil {
		w = &dirWalker{}
		walkers[dir] = w
	}
	walkersMu.Unlock()
	return w.files(dir)
}

func (w *dirWalker) files(dir string) []fs.DirEntry {
	w.mu.Lock()
	if w.cur == nil {
		mine := &dirWalk{done: make(chan struct{})}
		w.cur = mine
		w.mu.Unlock()
		w.run(mine, dir)
		return mine.files
	}
	if w.next == nil {
		w.next = &dirWalk{done: make(chan struct{})}
	}
	mine := w.next
	w.mu.Unlock()
	<-mine.done
	return mine.files
}

// run walks dir for the walk cur, wakes the ones waiting for it, and starts the
// walk that was waiting for it (in the background: nobody who asked for that one
// is the caller).
func (w *dirWalker) run(cur *dirWalk, dir string) {
	_ = walkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		cur.files = append(cur.files, d)
		return nil
	})
	w.mu.Lock()
	next := w.next
	w.cur, w.next = next, nil
	w.mu.Unlock()
	close(cur.done)
	if next != nil {
		go w.run(next, dir)
	}
}
