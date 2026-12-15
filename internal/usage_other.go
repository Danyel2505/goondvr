//go:build !windows

package internal

import "time"

// ProcessUsage says how much processor time (user + kernel) the program has used and how many bytes it
// has written to files, both since it started. It says false where the system does not tell.
func ProcessUsage() (cpu time.Duration, wrote uint64, ok bool) { return 0, 0, false }
