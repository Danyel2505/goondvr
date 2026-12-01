package router

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/mobile"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/gin-gonic/gin"
)

func mobileEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldC, oldM := server.Config, Mobile
	server.Config = &entity.Config{}
	svc, err := mobile.New(t.TempDir(), "8080", "test")
	if err != nil {
		t.Fatal(err)
	}
	Mobile = svc
	t.Cleanup(func() { svc.Stop(); server.Config, Mobile = oldC, oldM })
	r := gin.New()
	r.GET("/api/mobile", MobileStatus)
	r.POST("/api/mobile/settings", MobileApply)
	r.POST("/api/mobile/pair", MobilePair)
	r.POST("/api/mobile/revoke/:id", MobileRevoke)
	return r
}

func call(r *gin.Engine, method, path string, form url.Values, header bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if header {
		req.Header.Set("X-Requested-With", "goondvr")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestMobilePanelNeedsTheHeaderOfThePage(t *testing.T) {
	r := mobileEngine(t)
	// another site posting a form with the browser's saved login cannot reach these
	for _, c := range []struct{ m, p string }{{"GET", "/api/mobile"}, {"POST", "/api/mobile/settings"}, {"POST", "/api/mobile/pair"}, {"POST", "/api/mobile/revoke/x"}} {
		if w := call(r, c.m, c.p, url.Values{"enabled": {"true"}, "host": {"1.2.3.4"}}, false); w.Code != http.StatusForbidden {
			t.Errorf("%s %s without the header: %d", c.m, c.p, w.Code)
		}
	}
	if Mobile.Status().Enabled {
		t.Fatal("a request without the header changed the settings")
	}
	if w := call(r, "GET", "/api/mobile", nil, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"fingerprint"`) || strings.Contains(w.Body.String(), `"hash"`) {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	w := call(r, "POST", "/api/mobile/pair", url.Values{"host": {"100.64.1.2"}}, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "goondvr://pair?") || !strings.Contains(w.Body.String(), "h=100.64.1.2") {
		t.Fatalf("pair: %d %s", w.Code, w.Body.String())
	}
	if w := call(r, "POST", "/api/mobile/pair", url.Values{}, true); w.Code != 400 {
		t.Fatalf("pair without an address: %d", w.Code)
	}
	// settings with a port that is not valid are refused with a message, and nothing is turned on
	w = call(r, "POST", "/api/mobile/settings", url.Values{"enabled": {"true"}, "port": {"80"}, "allow": {"tailscale"}}, true)
	if !strings.Contains(w.Body.String(), `"error"`) || Mobile.Status().Enabled {
		t.Fatalf("settings: %s", w.Body.String())
	}
}
