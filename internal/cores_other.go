//go:build !windows

package internal

import (
	"os/exec"
	"time"
)

func sampleCoreLoad(time.Duration) ([]float64, error) { return nil, errNoCores }
func applyCores(uint64) error                         { return errNoCores }
func lowPrio(*exec.Cmd)                               {}
