package internal

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// The log file keeps what the console shows, plus lines of detail that only the file gets (every
// request to the site and what it answered), so that the file can be handed over to find out what
// went on. It never holds cookies, passwords or addresses with keys: requests are written without
// their query, and the settings only as "set" or "none".
//
// It is split in files of logMax bytes; the two before it are kept (logMax x 3 at most).
const logMax = 5 << 20

type rotator struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

// Whatever the lines say, an address never goes to the file with its query (the address of a video
// playlist holds a token) and a token of that kind (starts with "eyJ") never goes as it is.
var (
	urlQuery = regexp.MustCompile(`(https?://[^\s"'<>?]*)\?[^\s"'<>]*`)
	jwtLike  = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{16,}[A-Za-z0-9._-]*`)
)

func scrub(p []byte) []byte {
	if bytes.IndexByte(p, '?') >= 0 { // the usual line has none: no pattern is run for it
		p = urlQuery.ReplaceAll(p, []byte("$1?[query removed]"))
	}
	if bytes.Contains(p, []byte("eyJ")) {
		p = jwtLike.ReplaceAll(p, []byte("[token removed]"))
	}
	return p
}

func (r *rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n0 := len(p) // what the caller wrote, which is what it is told whatever is kept
	if r.f == nil {
		return n0, nil // closed after an error: the console goes on
	}
	p = scrub(p)
	if r.size+int64(len(p)) > logMax {
		r.f.Close()
		os.Remove(r.path + ".2")
		os.Rename(r.path+".1", r.path+".2")
		os.Rename(r.path, r.path+".1")
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			r.f = nil
			return n0, nil
		}
		r.f, r.size = f, 0
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	if err != nil {
		r.f.Close()
		r.f = nil
	}
	return n0, nil
}

var fileLog *log.Logger // lines for the file only; nil until StartLogFile

// StartLogFile makes everything written with the log package also go to path, and returns the
// absolute path. An empty path means no file.
func StartLogFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", err
	}
	st, _ := f.Stat()
	r := &rotator{path: path, f: f}
	if st != nil {
		r.size = st.Size()
	}
	fileLog = log.New(r, "", log.LstdFlags)
	log.SetOutput(io.MultiWriter(os.Stderr, r))
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return abs, nil
}

// Diag writes a line of detail to the log file only (the console would drown in them).
func Diag(format string, a ...any) {
	if l := fileLog; l != nil {
		l.Output(2, fmt.Sprintf("DIAG  "+format, a...))
	}
}
