package router

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HeapOfChaos/goondvr/router/view"
	"github.com/gin-gonic/gin"
)

func staticEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	fsys, err := view.StaticFS()
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(gzipMiddleware())
	r.GET("/static/*filepath", serveStatic(fsys))
	r.HEAD("/static/*filepath", serveStatic(fsys))
	r.GET("/big", func(c *gin.Context) { c.String(200, strings.Repeat("hello ", 1000)) })
	r.GET("/json", func(c *gin.Context) { c.JSON(200, map[string]string{"a": strings.Repeat("b", 2000)}) })
	r.GET("/updates", func(c *gin.Context) { c.Header("Content-Type", "text/event-stream"); c.String(200, "data: x\n\n") })
	r.POST("/none", func(c *gin.Context) { c.Status(204); c.Writer.WriteHeaderNow() })
	return r
}

func hit(r *gin.Engine, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestStaticFilesAreCompressedCachedAndTyped(t *testing.T) {
	r := staticEngine(t)
	gz := map[string]string{"Accept-Encoding": "gzip"}

	w := hit(r, "GET", "/static/tocas/tocas.min.css?v=1", gz)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("css: %d %v", w.Code, w.Header())
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("a versioned address must be cacheable for long, got %q", cc)
	}
	if body := gunzip(t, w.Body.Bytes()); !strings.Contains(body, "box-sizing") || len(w.Body.Bytes()) > len(body)/2 {
		t.Fatal("the css is not the real file or is not smaller")
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if w2 := hit(r, "GET", "/static/tocas/tocas.min.css", map[string]string{"If-None-Match": etag}); w2.Code != 304 || w2.Body.Len() != 0 {
		t.Fatalf("same ETag must give an empty 304, got %d (%d bytes)", w2.Code, w2.Body.Len())
	}
	if w3 := hit(r, "GET", "/static/tocas/tocas.min.css", nil); w3.Header().Get("Content-Encoding") != "" || !strings.Contains(w3.Body.String(), "box-sizing") {
		t.Fatal("a browser without gzip must get the plain file")
	}
	if cc := hit(r, "GET", "/static/scripts/htmx.min.js", nil).Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Fatalf("an address without version must not be immutable, got %q", cc)
	}
	if ct := hit(r, "GET", "/static/tocas/fonts/icons/fa-solid-900.woff2", gz); ct.Header().Get("Content-Type") != "font/woff2" || ct.Header().Get("Content-Encoding") != "" {
		t.Fatalf("woff2: %v", ct.Header())
	}
	if js := hit(r, "GET", "/static/tocas/tocas.min.js", nil); !strings.HasPrefix(js.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("js type: %v", js.Header())
	}
	if h := hit(r, "HEAD", "/static/tocas/tocas.min.css", nil); h.Code != 200 || h.Body.Len() != 0 {
		t.Fatalf("HEAD: %d %d", h.Code, h.Body.Len())
	}
	for _, p := range []string{"/static/nope.css", "/static/tocas", "/static/../router.go", "/static/%2e%2e/router.go"} {
		if c := hit(r, "GET", p, nil).Code; c != 404 && c != 301 {
			t.Fatalf("%s must not be served, got %d", p, c)
		}
	}
}

func TestGzipMiddleware(t *testing.T) {
	r := staticEngine(t)
	gz := map[string]string{"Accept-Encoding": "gzip"}
	for _, p := range []string{"/big", "/json"} {
		w := hit(r, "GET", p, gz)
		if w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() > 200 {
			t.Fatalf("%s must be compressed: %v (%d bytes)", p, w.Header(), w.Body.Len())
		}
		if !strings.Contains(gunzip(t, w.Body.Bytes()), "hello") && p == "/big" {
			t.Fatal("wrong content")
		}
		if plain := hit(r, "GET", p, nil); plain.Header().Get("Content-Encoding") != "" || plain.Body.Len() < 1000 {
			t.Fatalf("%s without gzip must stay plain", p)
		}
	}
	if w := hit(r, "GET", "/updates", gz); w.Header().Get("Content-Encoding") != "" {
		t.Fatal("the event stream must never be compressed")
	}
	if w := hit(r, "POST", "/none", gz); w.Code != http.StatusNoContent || w.Body.Len() != 0 || w.Header().Get("Content-Encoding") != "" {
		t.Fatalf("a 204 must stay empty: %d %v %d", w.Code, w.Header(), w.Body.Len())
	}
}
