package internal

import (
	"strings"
	"testing"
)

func TestTheSensorsLineSaysWhatWasReadAndLeavesOutWhatWasNot(t *testing.T) {
	s := sensorSample{util: 12.4, perf: 95, freq: 61, diskBytes: 3.5 * (1 << 20), diskOps: 41, diskBusy: 130,
		zones: []zoneTemp{{"TZ00", 41.04, 100}, {"TZ01", 78.5, 40}}}
	got := s.String()
	for _, want := range []string{"SENSORS ", "cpu-total=12%", "speed=61%-of-max", "performance=95%", "temp[TZ00]=41.0C ", "temp[TZ01]=78.5C(held-back-to 40%)",
		"disks-write=3.50MiB/s", "41/s", "disks-busy=100% (all programs)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "(held-back-to 100") {
		t.Fatal("a zone that holds nothing back said so")
	}
	none := sensorSample{util: -1, perf: -1, freq: -1, diskBytes: -1, diskOps: -1, diskBusy: -1}.String()
	if none != "SENSORS temp=no-zone-given-by-Windows" {
		t.Fatalf("with nothing read: %q", none)
	}
}

func TestSensorsAreOffWhenAskedAndSilentWhereTheyCannotBeRead(t *testing.T) {
	t.Setenv("GOONDVR_NO_SENSORS", "1")
	if Sensors() != "" {
		t.Fatal("it was turned off")
	}
}

func TestRecordedBytesAreCounted(t *testing.T) {
	before := Recorded()
	AddRecorded(1000)
	AddRecorded(-5)
	AddRecorded(0)
	if Recorded()-before != 1000 {
		t.Fatalf("counted %d", Recorded()-before)
	}
}
