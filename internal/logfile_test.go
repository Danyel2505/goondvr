package internal

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What the log package writes goes to the file too, Diag lines only to the file, and the file is
// split before it grows without end.
func TestTheLogFileKeepsTheConsoleAndTheDetailAndIsSplit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "goondvr.log")
	oldOut := log.Writer()
	defer func() { log.SetOutput(oldOut); fileLog = nil }()
	if _, err := StartLogFile(path); err != nil {
		t.Fatal(err)
	}
	log.Printf(" INFO [x] hello")
	Diag("HTTP GET host/path -> %d", 200)
	b, _ := os.ReadFile(path)
	s := string(b)
	if !strings.Contains(s, "INFO [x] hello") || !strings.Contains(s, "DIAG  HTTP GET host/path -> 200") {
		t.Fatalf("file: %q", s)
	}
	line := strings.Repeat("x", 1<<20)
	for i := 0; i < 12; i++ {
		Diag("%s", line)
	}
	for _, f := range []string{path, path + ".1", path + ".2"} {
		st, err := os.Stat(f)
		if err != nil || st.Size() > logMax+(1<<20) {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	if _, err := os.Stat(path + ".3"); err == nil {
		t.Fatal("more than two older files kept")
	}
}

func TestWithoutAPathThereIsNoFile(t *testing.T) {
	if p, err := StartLogFile(""); p != "" || err != nil {
		t.Fatal(p, err)
	}
	Diag("nothing happens") // must not panic
}
