package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/gin-gonic/gin"
)

func TestTheEventsEndpointAnswersWhatIsNew(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/events", Events)
	_, mark := internal.EventsSince(0)
	internal.Note("live", "chaturbate", "router_test_user", "")
	get := func(url string) (out struct {
		Last   uint64               `json:"last"`
		Events []internal.EventLine `json:"events"`
	}) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", url, w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	a := get("/api/events?since=" + strconv.FormatUint(mark, 10))
	if len(a.Events) != 1 || a.Events[0].User != "router_test_user" || a.Last != mark+1 {
		t.Fatalf("%+v", a)
	}
	if b := get("/api/events?since=" + strconv.FormatUint(a.Last, 10)); b.Events == nil || len(b.Events) != 0 {
		t.Fatalf("nothing new must be an empty list, not null: %+v", b)
	}
}
