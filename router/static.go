package router

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// The files of the page (Tocas, htmx, icons) are inside the program, so they never change while it runs:
// each one is read once, compressed once, and answered with an ETag and a long cache lifetime. A reload
// then costs a few "not modified" answers instead of downloading hundreds of kilobytes again (the
// embedded files carry no modification date, so the standard file server could not do this).

type staticFile struct {
	raw, gz []byte // gz is nil for files that do not compress (images, fonts)
	etag    string
	ctype   string
}

var (
	staticFiles sync.Map // name -> *staticFile (nil = does not exist)
	// Windows takes the types from the registry, where .js and .css are sometimes wrong, and does not know these.
	staticTypes = map[string]string{
		".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".json": "application/json",
		".webmanifest": "application/manifest+json", ".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon",
		".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8",
	}
	compressible = map[string]bool{".css": true, ".js": true, ".json": true, ".webmanifest": true, ".svg": true, ".txt": true}
)

func loadStatic(fsys fs.FS, name string) *staticFile {
	if v, ok := staticFiles.Load(name); ok {
		f, _ := v.(*staticFile)
		return f
	}
	var f *staticFile
	if fs.ValidPath(name) {
		if raw, err := fs.ReadFile(fsys, name); err == nil {
			ext := strings.ToLower(path.Ext(name))
			sum := sha256.Sum256(raw)
			f = &staticFile{raw: raw, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, ctype: staticTypes[ext]}
			if f.ctype == "" {
				if f.ctype = mime.TypeByExtension(ext); f.ctype == "" {
					f.ctype = http.DetectContentType(raw)
				}
			}
			if compressible[ext] {
				var b bytes.Buffer
				zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
				_, _ = zw.Write(raw)
				_ = zw.Close()
				f.gz = b.Bytes()
			}
		}
	}
	staticFiles.Store(name, f)
	return f
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

// serveStatic answers /static/... from the embedded files. A request with ?v=<version> (the page adds
// the program version to the files it loads) may be kept by the browser for a year: a new version of the
// program changes the address.
func serveStatic(fsys fs.FS) gin.HandlerFunc {
	return func(c *gin.Context) {
		f := loadStatic(fsys, strings.TrimPrefix(c.Param("filepath"), "/"))
		if f == nil {
			c.Status(http.StatusNotFound)
			return
		}
		h := c.Writer.Header()
		h.Set("ETag", f.etag)
		h.Set("Vary", "Accept-Encoding")
		if c.Query("v") != "" {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "public, max-age=86400")
		}
		if c.GetHeader("If-None-Match") == f.etag {
			c.Status(http.StatusNotModified)
			return
		}
		body := f.raw
		if f.gz != nil && acceptsGzip(c.Request) {
			h.Set("Content-Encoding", "gzip")
			body = f.gz
		}
		h.Set("Content-Type", f.ctype)
		h.Set("Content-Length", strconv.Itoa(len(body)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(body)
		}
	}
}
