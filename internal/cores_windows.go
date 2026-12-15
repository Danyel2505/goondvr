//go:build windows

package internal

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procQuerySystemInformation = syscall.NewLazyDLL("ntdll.dll").NewProc("NtQuerySystemInformation")
	procGetProcessAffinityMask = syscall.NewLazyDLL("kernel32.dll").NewProc("GetProcessAffinityMask")
	procSetProcessAffinityMask = syscall.NewLazyDLL("kernel32.dll").NewProc("SetProcessAffinityMask")
)

// SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION: one per logical processor (48 bytes, padding included).
type processorTimes struct {
	Idle, Kernel, User, Dpc, Interrupt int64 // 100 ns units; Kernel includes Idle
	InterruptCount                     uint32
	_                                  uint32
}

const systemProcessorPerformanceInformation = 8

func readProcessorTimes() ([]processorTimes, error) {
	buf := make([]processorTimes, 256)
	var got uint32
	status, _, _ := procQuerySystemInformation.Call(systemProcessorPerformanceInformation,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))*unsafe.Sizeof(buf[0]), uintptr(unsafe.Pointer(&got)))
	if status != 0 {
		return nil, fmt.Errorf("NtQuerySystemInformation: status 0x%x", status)
	}
	n := int(got) / int(unsafe.Sizeof(buf[0]))
	if n == 0 || n > len(buf) {
		return nil, fmt.Errorf("NtQuerySystemInformation: %d bytes for %d processors", got, len(buf))
	}
	return buf[:n], nil
}

// The cores the program had when it started: if that was not every core, somebody chose them.
var first struct {
	once      sync.Once
	proc, sys uintptr
	err       error
}

func firstMasks() (proc, sys uintptr, err error) {
	first.once.Do(func() {
		h, _ := syscall.GetCurrentProcess()
		r, _, e := procGetProcessAffinityMask.Call(uintptr(h), uintptr(unsafe.Pointer(&first.proc)), uintptr(unsafe.Pointer(&first.sys)))
		if r == 0 {
			first.err = fmt.Errorf("GetProcessAffinityMask: %w", e)
		}
	})
	return first.proc, first.sys, first.err
}

func sampleCoreLoad(d time.Duration) ([]float64, error) {
	proc, sys, err := firstMasks()
	if err != nil {
		return nil, err
	}
	if proc != sys {
		return nil, errOwnCores
	}
	a, err := readProcessorTimes()
	if err != nil {
		return nil, err
	}
	time.Sleep(d)
	b, err := readProcessorTimes()
	if err != nil {
		return nil, err
	}
	if len(a) != len(b) {
		return nil, errors.New("the number of processors changed while looking at them")
	}
	out := make([]float64, len(a))
	for i := range a {
		total := (b[i].Kernel - a[i].Kernel) + (b[i].User - a[i].User)
		if total > 0 {
			out[i] = max(1-float64(b[i].Idle-a[i].Idle)/float64(total), 0)
			if out[i] > 1 {
				out[i] = 1
			}
		}
	}
	return out, nil
}

// applyCores keeps the program (and what it starts from now on) on the cores of mask; 0 gives back
// the ones it had at the start.
func applyCores(mask uint64) error {
	proc, sys, err := firstMasks()
	if err != nil {
		return err
	}
	m := uintptr(mask)
	if mask == 0 {
		m = proc
	}
	if m == 0 || m&^sys != 0 {
		return fmt.Errorf("cores %#x are not all there (the computer has %#x)", m, sys)
	}
	h, _ := syscall.GetCurrentProcess()
	if r, _, e := procSetProcessAffinityMask.Call(uintptr(h), m); r == 0 {
		return fmt.Errorf("SetProcessAffinityMask: %w", e)
	}
	return nil
}

const belowNormalPriorityClass = 0x00004000

func lowPrio(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= belowNormalPriorityClass
}
