package internal

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// What Windows tells, without a driver and without asking for administrator rights, about the speed of
// the processor, the temperature zones of the computer and the writes to the disks. It goes to the log
// file so that a heat or wear problem can be looked at with numbers. (It is the temperature zones the
// maker of the computer declared, which are often not the processor itself and sometimes none: the real
// temperature of the processor needs a program with a driver. The speed of the processor is the honest
// sign of heat: it falls below the maximum when the computer holds it back.) Set GOONDVR_NO_SENSORS to
// any value to turn it off.

var errNoSensors = errors.New("the sensors are only read on Windows")

type zoneTemp struct {
	name    string
	celsius float64
	passive float64 // % of the speed the zone allows; -1 = not given
}

// sensorSample holds what was read; -1 means "not given".
type sensorSample struct {
	util, perf, freq             float64 // % of processor use of the whole computer, % of the base speed, % of the maximum speed
	diskBytes, diskOps, diskBusy float64 // writes of all programs: bytes/s, operations/s, % of time busy
	zones                        []zoneTemp
}

func (s sensorSample) String() string {
	var p []string
	if s.util >= 0 {
		p = append(p, fmt.Sprintf("cpu-total=%.0f%%", s.util))
	}
	if s.freq >= 0 {
		p = append(p, fmt.Sprintf("speed=%.0f%%-of-max", s.freq))
	}
	if s.perf >= 0 {
		p = append(p, fmt.Sprintf("performance=%.0f%%", s.perf))
	}
	for _, z := range s.zones {
		t := fmt.Sprintf("temp[%s]=%.1fC", z.name, z.celsius)
		if z.passive >= 0 && z.passive < 100 {
			t += fmt.Sprintf("(held-back-to %.0f%%)", z.passive)
		}
		p = append(p, t)
	}
	if len(s.zones) == 0 {
		p = append(p, "temp=no-zone-given-by-Windows")
	}
	if s.diskBytes >= 0 {
		p = append(p, fmt.Sprintf("disks-write=%.2fMiB/s", s.diskBytes/(1<<20)))
	}
	if s.diskOps >= 0 {
		p = append(p, fmt.Sprintf("%.0f/s", s.diskOps))
	}
	if s.diskBusy >= 0 {
		busy := s.diskBusy
		if busy > 100 {
			busy = 100
		}
		p = append(p, fmt.Sprintf("disks-busy=%.0f%% (all programs)", busy))
	}
	return "SENSORS " + strings.Join(p, " ")
}

var sensorsFailed sync.Once

// Sensors gives the line for the log, or "" when there is nothing to say (turned off, or not Windows).
// The rates (processor use, disk) are the average since the last call; the first call has none.
func Sensors() string {
	if os.Getenv("GOONDVR_NO_SENSORS") != "" {
		return ""
	}
	s, err := readSensors()
	if err != nil {
		if errors.Is(err, errNoSensors) {
			return ""
		}
		var say string
		sensorsFailed.Do(func() { say = "SENSORS could not be read: " + err.Error() }) // once is enough
		return say
	}
	return s.String()
}

func sortZones(z []zoneTemp) {
	sort.Slice(z, func(i, j int) bool { return z[i].name < z[j].name })
}
