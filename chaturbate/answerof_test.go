package chaturbate

import "testing"

func TestAnswerOfShowsAShortTextInsteadOfAPlaylist(t *testing.T) {
	if got := answerOf("w3: cache_closed\n"); got != ` (the video server answered "w3: cache_closed")` {
		t.Fatalf("got %q", got)
	}
	for _, body := range []string{"", "#EXTM3U\n#EXT-X-VERSION:3", "<html>" + string(make([]byte, 200))} {
		if got := answerOf(body); got != "" {
			t.Fatalf("%q must not be shown, got %q", body[:min(len(body), 20)], got)
		}
	}
}
