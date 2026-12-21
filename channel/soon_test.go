package channel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/site"
)

// askSite records how the look at the channel was asked and then says "offline".
type askSite struct{ soon chan bool }

func (a askSite) FetchStream(ctx context.Context, _ *internal.Req, _ string) (*site.StreamInfo, error) {
	a.soon <- internal.IsSoon(ctx)
	return nil, nil
}
func (askSite) FetchLastBroadcast(context.Context, *internal.Req, string) (int64, error) {
	return 0, nil
}

// A channel on the air is looked at before the checks already in line (its recording is waiting);
// one that is not on the air waits its turn like the rest.
func TestTheLookAtAChannelOnTheAirJumpsTheLine(t *testing.T) {
	for _, onAir := range []bool{true, false} {
		ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
		ch.setAvailable(onAir)
		a := askSite{soon: make(chan bool, 1)}
		err := ch.RecordStream(context.Background(), 1, a, internal.NewReq())
		if !errors.Is(err, internal.ErrChannelOffline) {
			t.Fatalf("onAir=%v: %v", onAir, err)
		}
		if got := <-a.soon; got != onAir {
			t.Fatalf("on the air=%v but the look was soon=%v", onAir, got)
		}
	}
}

func TestTheLogSaysWhenTheVideoServerLostTheStream(t *testing.T) {
	d := `HTTP 403 from edge5.live.mmcdn.com/v1/edge/streams/x/chunklist.m3u8; content-type="text/plain" body="w3: session_missed"`
	if !videoSessionLost(d) || videoAnswer(d) != "w3: session_missed" {
		t.Fatal("session_missed is the server dropping the stream")
	}
	for _, other := range []string{"", "HTTP 403 ... body=\"w3: viewer_restricted\"", "w3: password_mismatched", "Just a moment..."} {
		if videoSessionLost(other) {
			t.Fatalf("%q is not a lost session", other)
		}
	}
}
