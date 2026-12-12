package chaturbate

import (
	"errors"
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
	for _, want := range []string{`room_status="private"`, `hls_source=""`, `num_users=12`, `edge_region="us-west"`, `summary_card_image="<url>"`, `allow_private_shows=true`} {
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
