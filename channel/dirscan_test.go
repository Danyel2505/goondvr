package channel

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func sum(files []fs.DirEntry, prefix string) (n int64) {
	for _, f := range files {
		if info, err := f.Info(); err == nil && strings.HasPrefix(f.Name(), prefix) {
			n += info.Size()
		}
	}
	return n
}

func TestDirFilesSeesTheFilesOfTheTreeAndOnlyWhatWasWrittenBeforeTheCall(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "alice_1.ts", "alice_2.ts", "bob_1.ts", "sub/alice_3.mp4")
	if got := sum(dirFiles(dir), "alice"); got != 300 {
		t.Fatalf("alice: %d, want 300 (the sub-folders count)", got)
	}
	writeFiles(t, dir, "alice_4.ts") // just written, then asked: it must be counted
	if got := sum(dirFiles(dir), "alice"); got != 400 {
		t.Fatalf("a file written before the call was not counted: %d", got)
	}
	if got := sum(dirFiles(filepath.Join(dir, "missing")), "alice"); got != 0 {
		t.Fatalf("a folder that does not exist has %d bytes", got)
	}
}

// 300 channels ask at start-up: they used to walk the folder 300 times.
func TestARushOfScansSharesItsWalks(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 300; i++ {
		writeFiles(t, dir, "user"+string(rune('a'+i%26))+"_"+time.Duration(i).String()+".ts")
	}
	var walks atomic.Int32
	old := walkDir
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		walks.Add(1)
		time.Sleep(30 * time.Millisecond) // a slow disk: the others queue up meanwhile
		return filepath.WalkDir(root, fn)
	}
	t.Cleanup(func() { walkDir = old })

	var wg sync.WaitGroup
	for i := 0; i < 300; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n := len(dirFiles(dir)); n != 300 {
				t.Errorf("%d files, want 300", n)
			}
		}()
	}
	wg.Wait()
	if n := walks.Load(); n > 3 {
		t.Fatalf("300 requests made %d walks", n)
	}
}
