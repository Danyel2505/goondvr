package mobile

import (
	"bytes"
	"log"
	"net"
	"strings"
	"testing"
)

func TestRefusedIsLoggedOncePerAddress(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(log.Writer())
	l := &filterListener{mode: AllowTailscale}
	a := &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 5555}
	l.refused(a)
	l.refused(&net.TCPAddr{IP: a.IP, Port: 6666}) // same address, other port: not reported again
	l.refused(&net.TCPAddr{IP: net.ParseIP("10.0.0.9"), Port: 1})
	out := buf.String()
	if n := strings.Count(out, "refused"); n != 2 {
		t.Fatalf("want 2 lines (one per address), got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "192.168.1.5") || !strings.Contains(out, "(tailscale)") {
		t.Fatalf("the line must name the address and the mode:\n%s", out)
	}
}
