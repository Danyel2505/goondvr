//go:build windows

package internal

import (
	"syscall"
	"time"
	"unsafe"
)

var procGetProcessIoCounters = syscall.NewLazyDLL("kernel32.dll").NewProc("GetProcessIoCounters")

// IO_COUNTERS: operations and bytes read, written and other, since the process started.
type ioCounters struct {
	ReadOps, WriteOps, OtherOps       uint64
	ReadBytes, WriteBytes, OtherBytes uint64
}

// ProcessUsage says how much processor time (user + kernel) the program has used and how many bytes it
// has written to files, both since it started. It says false where the system does not tell.
func ProcessUsage() (cpu time.Duration, wrote uint64, ok bool) {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0, false
	}
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0, 0, false
	}
	var io ioCounters
	if r, _, _ := procGetProcessIoCounters.Call(uintptr(h), uintptr(unsafe.Pointer(&io))); r == 0 {
		return 0, 0, false
	}
	ft := func(f syscall.Filetime) time.Duration {
		return time.Duration(int64(f.HighDateTime)<<32|int64(f.LowDateTime)) * 100
	} // 100 ns units
	return ft(kernel) + ft(user), io.WriteBytes, true
}
