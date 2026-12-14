package chaturbate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
)

// When the site says "private" the log can show what it really answered, without addresses or
// anything that belongs to the viewer.
func TestAPrivateAnswerCarriesWhatTheSiteSaid(t *testing.T) {
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	body := `{"room_status":"private","hls_source":"","num_users":12,"edge_region":"us-west","viewer_username":"me","csrf_token":"abc","summary_card_image":"https://img/x.jpg","tokens":5,"allow_private_shows":true}`
	_, err := parseAPIStream("x", body)
	if !errors.Is(err, internal.ErrPrivateStream) {
		t.Fatalf("still a private show for everything that checks it: %v", err)
	}
	d := internal.Detail(err)
	for _, want := range []string{`room_status="private"`, `hls_source=""`, `num_users=12`, `edge_region="us-west"`, `allow_private_shows=true`} {
		if !strings.Contains(d, want) {
			t.Errorf("detail lacks %s: %s", want, d)
		}
	}
	for _, secret := range []string{"viewer_username", "csrf", "abc", "tokens", `"me"`} {
		if strings.Contains(d, secret) {
			t.Errorf("detail leaks %s: %s", secret, d)
		}
	}
}

func TestAnAnswerThatIsNotJSONIsShownShort(t *testing.T) {
	d := roomDetail("<html>" + strings.Repeat("x", 500))
	if !strings.Contains(d, "not JSON") || len(d) > 150 {
		t.Fatalf("%q", d)
	}
}

// The answer has dozens of fields about the broadcaster that explain nothing: the ones that say why the
// room is not on the air come first, so a long answer cannot cut them off.
func TestTheDecisiveFieldsComeFirst(t *testing.T) {
	body := `{"age":19,"allow_anonymous_tipping":false,"apps_running":"[]","broadcaster_gender":"female","broadcaster_uid":"T4EW25C","room_status":"offline","hls_source":"","zzz_last":1}`
	d := roomDetail(body)
	if !strings.HasPrefix(d, `room_status="offline" hls_source=""`) {
		t.Fatalf("decisive fields not first: %s", d)
	}
	if strings.Contains(d, "broadcaster_uid") || strings.Contains(d, "apps_running") {
		t.Fatalf("noise shown: %s", d)
	}
	if !strings.Contains(d, "more fields not shown") {
		t.Fatalf("does not say it left some out: %s", d)
	}
}

// A field of an odd type must not turn the answer into "not parseable": the rest is read, and the
// log says which field was odd. An answer that is not JSON at all is explained too.
func TestAnOddFieldDoesNotHideTheRoomStatus(t *testing.T) {
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	_, err := parseAPIStream("x", `{"room_status":"private","hls_source":"","num_viewers":"n/a"}`)
	if !errors.Is(err, internal.ErrPrivateStream) || !strings.Contains(internal.Detail(err), "num_viewers") {
		t.Fatalf("%v / %q", err, internal.Detail(err))
	}
	stream, err := parseAPIStream("x", `{"room_status":"public","hls_source":"https://x/a.m3u8","num_viewers":"n/a"}`)
	if err != nil || stream.HLSSource == "" {
		t.Fatalf("a room on the air with an odd field must still record: %v", err)
	}
	_, err = parseAPIStream("x", `{"room_status":"private","hls_source":,}`)
	if !errors.Is(err, internal.ErrPrivateStream) || !strings.Contains(internal.Detail(err), "not JSON") {
		t.Fatalf("%v / %q", err, internal.Detail(err))
	}
}

// The log line is short for an answer that explains itself and complete for any other.
func TestTheLogLineIsShortForAPublicRoomAndFullForAPrivateOne(t *testing.T) {
	if got := roomLine("public", true, `{"room_status":"public","hls_source":"https://x/y.m3u8"}`); got != `room_status="public" hls=true` {
		t.Fatalf("public: %q", got)
	}
	if got := roomLine("offline", false, `{"room_status":"offline"}`); got != `room_status="offline" hls=false` {
		t.Fatalf("offline: %q", got)
	}
	got := roomLine("private", false, `{"room_status":"private","num_users":12,"cookie":"abc"}`)
	if !strings.Contains(got, `room_status="private"`) || strings.Contains(got, "abc") {
		t.Fatalf("private: %q", got)
	}
}

// A room API that answers 403 is a refusal, not a private show: it can be told apart (and the
// browser fallback is tried), and what the site said is kept.
func TestARoomAnswering403IsARefusalNotAPrivateShow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("error code: 1020"))
	}))
	defer srv.Close()
	old := server.Config
	server.Config = &entity.Config{Domain: srv.URL + "/"}
	defer func() { server.Config = old }()
	_, err := FetchStream(context.Background(), internal.NewReq(), "someone")
	if !errors.Is(err, internal.ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if d := internal.Detail(err); !strings.Contains(d, "HTTP 403") || !strings.Contains(d, "error code: 1020") {
		t.Fatalf("detail = %q", d)
	}
}

// The log says where the video address points, but never what its query holds.
func TestTheLogSaysWhereTheVideoAddressPointsButNotItsQueryValues(t *testing.T) {
	got := hlsBrief("https://edge9-aus.live.mmcdn.com/v1/edge/streams/origin.x.01/llhls.m3u8?token=SECRET&b=2")
	if got != " hls_host=edge9-aus.live.mmcdn.com hls_query=[b token]" || strings.Contains(got, "SECRET") {
		t.Fatalf("got %q", got)
	}
	if hlsBrief("") != "" {
		t.Fatal("an empty address must say nothing")
	}
}

// A banned, deleted or region-closed room is a channel that is not there: not a refusal to be
// tried again with a browser, and not a private show.
func TestABannedRoomIsNotFoundNotARefusal(t *testing.T) {
	for _, detail := range []string{"This room has been banned.", "Room is deleted", "This room is not available to your region or gender."} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"status":403,"detail":"` + detail + `","code":"access-denied"}`))
		}))
		old := server.Config
		server.Config = &entity.Config{Domain: srv.URL + "/"}
		_, err := FetchStream(context.Background(), internal.NewReq(), "gone_"+strings.ReplaceAll(detail[:6], " ", "_"))
		_, perr := (&Chaturbate{}).FetchAvailability(context.Background(), internal.NewReq(), "probe_"+strings.ReplaceAll(detail[:6], " ", "_")) // a probe says the same
		server.Config = old
		srv.Close()
		if !errors.Is(perr, internal.ErrChannelNotFound) || errors.Is(perr, internal.ErrForbidden) {
			t.Fatalf("%s: probe err = %v", detail, perr)
		}
		if !errors.Is(err, internal.ErrChannelNotFound) || errors.Is(err, internal.ErrForbidden) || errors.Is(err, internal.ErrPrivateStream) {
			t.Fatalf("%s: err = %v", detail, err)
		}
		if internal.Detail(err) != detail {
			t.Fatalf("%s: detail = %q", detail, internal.Detail(err))
		}
	}
}
