package router

import (
	"compress/gzip"
	"io"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// gzipMiddleware compresses the answers that are text (the dashboard page is hundreds of kilobytes
// of HTML, a few percent of that once compressed). The event stream, the pictures and the static files
// are left alone: the stream must not be held back, pictures are already compressed and the static
// files are compressed once in static.go.
func gzipMiddleware() gin.HandlerFunc {
	pool := sync.Pool{New: func() any { zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed); return zw }}
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if !acceptsGzip(c.Request) || strings.HasPrefix(p, "/updates") || strings.HasPrefix(p, "/thumb/") ||
			strings.HasPrefix(p, "/live-thumb/") || strings.HasPrefix(p, "/static/") {
			return
		}
		g := &gzipWriter{ResponseWriter: c.Writer, pool: &pool}
		c.Writer = g
		defer g.finish()
		c.Next()
	}
}

type gzipWriter struct {
	gin.ResponseWriter
	pool    *sync.Pool
	zw      *gzip.Writer
	decided bool
}

// decide is called before the first byte of the body: only HTML, JSON and plain text are compressed.
func (g *gzipWriter) decide() {
	g.decided = true
	h := g.Header()
	ct := h.Get("Content-Type")
	if h.Get("Content-Encoding") != "" || !(strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/plain")) {
		return
	}
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Del("Content-Length")
	g.zw = g.pool.Get().(*gzip.Writer)
	g.zw.Reset(g.ResponseWriter)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.decided {
		g.decide()
	}
	if g.zw != nil {
		return g.zw.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipWriter) WriteString(s string) (int, error) { return g.Write([]byte(s)) }

func (g *gzipWriter) Flush() {
	if g.zw != nil {
		_ = g.zw.Flush()
	}
	g.ResponseWriter.Flush()
}

func (g *gzipWriter) finish() {
	if g.zw != nil {
		_ = g.zw.Close()
		g.pool.Put(g.zw)
		g.zw = nil
	}
}
