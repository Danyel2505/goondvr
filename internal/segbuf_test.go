package internal

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// BenchmarkGetSegmentBytes is BenchmarkGetBytesSegment with the buffers of the optimized
// recording method: after the first segment nothing is allocated for the body.
func BenchmarkGetSegmentBytes(b *testing.B) {
	useConfig(b)
	srv := serve(b, 200, "video/mp2t", bytes.Repeat([]byte{0x47, 0x1f, 0xff, 0x10}, 2<<18))
	req := NewMediaReq()
	b.ReportAllocs()
	b.SetBytes(2 << 20)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := req.GetSegmentBytes(context.Background(), srv.URL)
		if err != nil || len(got) != 2<<20 {
			b.Fatalf("len %d, err %v", len(got), err)
		}
		PutSegBuf(got)
	}
}

// The same bytes come back whether the answer has a length or comes in chunks, and a
// buffer that is reused never shows what it held before.
func TestSegmentBytesMatchGetBytesAndReuseIsClean(t *testing.T) {
	useConfig(t)
	big, small := segment(1<<20), segment(4096)
	chunked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		body := big
		if r.URL.Path == "/small" {
			body = small
		}
		for off := 0; off < len(body); off += 7000 { // no Content-Length
			_, _ = w.Write(body[off:min(off+7000, len(body))])
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(chunked.Close)
	sized := serve(t, 200, "video/mp4", big)

	for _, url := range []string{sized.URL, chunked.URL} {
		for i := 0; i < 3; i++ { // big, small and big again through the same pool
			for _, c := range []struct {
				path string
				want []byte
			}{{"", big}, {"/small", small}, {"", big}} {
				if url == sized.URL && c.path != "" {
					continue
				}
				got, err := NewMediaReq().GetSegmentBytes(context.Background(), url+c.path)
				if err != nil || !bytes.Equal(got, c.want) {
					t.Fatalf("%s%s: %d bytes (want %d), err %v", url, c.path, len(got), len(c.want), err)
				}
				PutSegBuf(got)
			}
		}
	}
}

func TestSegmentBytesErrorsAreTheSame(t *testing.T) {
	useConfig(t)
	srv := serve(t, 403, "text/html; charset=utf-8", []byte("<html><title>Just a moment...</title></html>"))
	if got, err := NewMediaReq().GetSegmentBytes(context.Background(), srv.URL); got != nil || !errors.Is(err, ErrCloudflareBlocked) {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
	srv = serve(t, 403, "video/mp4", []byte("denied"))
	if _, err := NewMediaReq().GetSegmentBytes(context.Background(), srv.URL); !errors.Is(err, ErrPrivateStream) {
		t.Fatalf("a 403 is a private stream: %v", err)
	}
}

func TestPutSegBufIgnoresWhatIsNotWorthKeeping(t *testing.T) {
	PutSegBuf(nil)
	PutSegBuf(make([]byte, 0, segBufMax+1))
	if b := SegBuf(10); len(b) != 0 || cap(b) < 10 {
		t.Fatalf("SegBuf(10): len %d cap %d", len(b), cap(b))
	}
}
