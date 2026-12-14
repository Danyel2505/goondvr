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

// Whatever a line says, the file gets no query of an address and no token as it is, and the
// caller is told its whole line was written.
func TestTheLogFileNeverKeepsAQueryOrAToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goondvr.log")
	oldOut := log.Writer()
	defer func() { log.SetOutput(oldOut); fileLog = nil }()
	if _, err := StartLogFile(path); err != nil {
		t.Fatal(err)
	}
	const jwt = "eyJhbGciOiJkaXIiLCJlbmMiOiJBMjU2R0NNIn0.AAAAAAAAAAAAAAAA.BBBBBBBBBBBBBBBBBBBB"
	log.Printf(`client do: Get "https://edge1-aus.live.mmcdn.com/v1/llhls.m3u8?token=%s&a=1": dial tcp: refused`, jwt)
	log.Printf("a bare token %s and a question? yes", jwt)
	Diag("see http://x.test/p?k=SECRET2 and go on")
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, bad := range []string{"eyJ", "token=", "SECRET2", "a=1"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%q kept: %s", bad, s)
		}
	}
	for _, want := range []string{"edge1-aus.live.mmcdn.com/v1/llhls.m3u8?[query removed]", `": dial tcp: refused`, "[token removed] and a question? yes", "http://x.test/p?[query removed] and go on"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%q missing: %s", want, s)
		}
	}
	var r rotator // the caller is told what it wrote, not what is kept
	if n, _ := r.Write([]byte("abc ?x")); n != 6 {
		t.Fatalf("n = %d", n)
	}
}
