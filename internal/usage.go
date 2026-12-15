package internal

import "sync/atomic"

var recorded atomic.Uint64

// AddRecorded counts bytes that went into recordings, so that the log can tell them apart from every
// other write of the program (the log file, the lists, the indexes).
func AddRecorded(n int) {
	if n > 0 {
		recorded.Add(uint64(n))
	}
}

// Recorded is how many bytes went into recordings since the program started.
func Recorded() uint64 { return recorded.Load() }
