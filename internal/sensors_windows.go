//go:build windows

package internal

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

// The performance counters of Windows (pdh.dll), asked for by their English names so that they work in
// any language of Windows.
var (
	pdhDLL                          = syscall.NewLazyDLL("pdh.dll")
	procPdhOpenQuery                = pdhDLL.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounter        = pdhDLL.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData         = pdhDLL.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterValue = pdhDLL.NewProc("PdhGetFormattedCounterValue")
	procPdhGetFormattedCounterArray = pdhDLL.NewProc("PdhGetFormattedCounterArrayW")
)

const (
	pdhFmtDouble = 0x00000200
	pdhMoreData  = 0x800007D2
)

// PDH_FMT_COUNTERVALUE with the value as a double (16 bytes).
type pdhValue struct {
	Status uint32
	_      uint32
	Value  float64
}

// PDH_FMT_COUNTERVALUE_ITEM_W (24 bytes): the name points into the same buffer, after the items.
type pdhItem struct {
	Name  *uint16
	Value pdhValue
}

var pdhNow struct {
	once                                           sync.Once
	err                                            error
	query                                          uintptr
	util, perf, freq, diskBytes, diskOps, diskBusy uintptr
	temp, passive                                  uintptr
	tempTenths                                     bool // the temperature counter is in tenths of Kelvin
}

func pdhAdd(path string) uintptr {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}
	var h uintptr
	if r, _, _ := procPdhAddEnglishCounter.Call(pdhNow.query, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&h))); uint32(r) != 0 {
		return 0 // this Windows does not have that counter: the rest still work
	}
	return h
}

func pdhInit() {
	var q uintptr
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&q))); uint32(r) != 0 {
		pdhNow.err = fmt.Errorf("PdhOpenQuery: status 0x%x", uint32(r))
		return
	}
	n := &pdhNow
	n.query = q
	n.util = pdhAdd(`\Processor Information(_Total)\% Processor Utility`)
	n.perf = pdhAdd(`\Processor Information(_Total)\% Processor Performance`)
	n.freq = pdhAdd(`\Processor Information(_Total)\% of Maximum Frequency`)
	n.diskBytes = pdhAdd(`\PhysicalDisk(_Total)\Disk Write Bytes/sec`)
	n.diskOps = pdhAdd(`\PhysicalDisk(_Total)\Disk Writes/sec`)
	n.diskBusy = pdhAdd(`\PhysicalDisk(_Total)\% Disk Time`)
	if n.temp = pdhAdd(`\Thermal Zone Information(*)\High Precision Temperature`); n.temp != 0 {
		n.tempTenths = true
	} else {
		n.temp = pdhAdd(`\Thermal Zone Information(*)\Temperature`)
	}
	n.passive = pdhAdd(`\Thermal Zone Information(*)\% Passive Limit`)
	if n.util|n.perf|n.freq|n.diskBytes|n.diskOps|n.diskBusy|n.temp|n.passive == 0 {
		n.err = errors.New("this Windows has none of the performance counters")
		return
	}
	procPdhCollectQueryData.Call(q) // the first reading: the rates exist from the second one on
}

// pdhOne reads a counter with a single value; false when it is not there or has no data yet.
func pdhOne(h uintptr) (float64, bool) {
	if h == 0 {
		return -1, false
	}
	var v pdhValue
	if r, _, _ := procPdhGetFormattedCounterValue.Call(h, pdhFmtDouble, 0, uintptr(unsafe.Pointer(&v))); uint32(r) != 0 || v.Status > 1 {
		return -1, false
	}
	return v.Value, true
}

// pdhMany reads a counter with one value per instance (the temperature zones).
func pdhMany(h uintptr) map[string]float64 {
	if h == 0 {
		return nil
	}
	var size, count uint32
	r, _, _ := procPdhGetFormattedCounterArray.Call(h, pdhFmtDouble, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(r) != pdhMoreData || size == 0 || size > 1<<20 {
		return nil
	}
	buf := make([]uint64, (size+7)/8) // 8-byte aligned, as the items need
	r, _, _ = procPdhGetFormattedCounterArray.Call(h, pdhFmtDouble, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
	itemSize := unsafe.Sizeof(pdhItem{})
	if uint32(r) != 0 || uintptr(count)*itemSize > uintptr(size) {
		return nil
	}
	base := uintptr(unsafe.Pointer(&buf[0]))
	end := base + uintptr(size)
	out := map[string]float64{}
	for i := uintptr(0); i < uintptr(count); i++ {
		it := (*pdhItem)(unsafe.Add(unsafe.Pointer(&buf[0]), i*itemSize))
		name := uintptr(unsafe.Pointer(it.Name))
		if it.Value.Status > 1 || name < base || name >= end {
			continue
		}
		out[syscall.UTF16ToString(unsafe.Slice(it.Name, (end-name)/2))] = it.Value.Value // stops at the first 0
	}
	return out
}

func readSensors() (sensorSample, error) {
	first := false
	pdhNow.once.Do(func() { pdhInit(); first = true })
	if pdhNow.err != nil {
		return sensorSample{}, pdhNow.err
	}
	if !first {
		if r, _, _ := procPdhCollectQueryData.Call(pdhNow.query); uint32(r) != 0 {
			return sensorSample{}, fmt.Errorf("PdhCollectQueryData: status 0x%x", uint32(r))
		}
	}
	s := sensorSample{util: -1, perf: -1, freq: -1, diskBytes: -1, diskOps: -1, diskBusy: -1}
	if !first { // a rate needs two readings
		s.util, _ = pdhOne(pdhNow.util)
		s.perf, _ = pdhOne(pdhNow.perf)
		s.freq, _ = pdhOne(pdhNow.freq)
		s.diskBytes, _ = pdhOne(pdhNow.diskBytes)
		s.diskOps, _ = pdhOne(pdhNow.diskOps)
		s.diskBusy, _ = pdhOne(pdhNow.diskBusy)
	}
	passive := pdhMany(pdhNow.passive)
	for name, v := range pdhMany(pdhNow.temp) {
		c := v - 273.15 // Kelvin
		if pdhNow.tempTenths {
			c = v/10 - 273.15
		}
		if c <= 0 || c >= 130 {
			continue // not a temperature
		}
		z := zoneTemp{name: name, celsius: c, passive: -1}
		if p, ok := passive[name]; ok {
			z.passive = p
		}
		s.zones = append(s.zones, z)
	}
	sortZones(s.zones)
	return s, nil
}
