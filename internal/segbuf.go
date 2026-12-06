package internal

import (
	"bytes"
	"io"
	"sync"
)

// The optimized recording method reads every media segment into a buffer taken from this
// pool and hands it back once the segment is written, instead of leaving a few megabytes of
// garbage per second and channel for the collector.
var segPool sync.Pool // of *[]byte

const (
	segBufMin = 256 << 10 // what a read starts with when the size of the body is not known
	segBufMax = 8 << 20   // a larger buffer is not worth keeping
)

// SegBuf returns an empty slice with room for n bytes. Give it back with PutSegBuf when
// nothing refers to it any more.
func SegBuf(n int) []byte {
	if p, ok := segPool.Get().(*[]byte); ok {
		if cap(*p) >= n {
			return (*p)[:0]
		}
		// too small for this one: drop it and let the next one grow
	}
	return make([]byte, 0, max(n, segBufMin))
}

// PutSegBuf gives a buffer back to the pool; b must not be used afterwards. A nil or
// oversized slice is ignored.
func PutSegBuf(b []byte) {
	if c := cap(b); c == 0 || c > segBufMax {
		return
	}
	b = b[:0]
	segPool.Put(&b) // the 24-byte header is the only allocation; the buffer is what matters
}

// readBodyPooled is readBody into a buffer of the pool.
func readBodyPooled(body io.Reader, length int64) ([]byte, error) {
	hint := segBufMin
	if length > 0 && length <= 64<<20 {
		hint = int(length) + bytes.MinRead
	}
	buf := bytes.NewBuffer(SegBuf(hint))
	_, err := buf.ReadFrom(body)
	return buf.Bytes(), err
}
