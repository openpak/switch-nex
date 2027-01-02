package smm2store

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConsolePreview(t *testing.T) {
	var count int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		if (!strings.HasPrefix(r.URL.Path, "/bucket/relation/123/") && !strings.HasPrefix(r.URL.Path, "/bucket/comment/") && !strings.HasPrefix(r.URL.Path, "/bucket/world/")) || len(r.URL.Query().Get("X-Amz-Signature")) != 64 {
			t.Errorf("wrong upstream request %q", r.URL.Path)
		}
		w.Write([]byte("image"))
	}))
	defer upstream.Close()
	now := time.Unix(1800000000, 0)
	b := NewBlobs(S3Config{Endpoint: upstream.URL, PublicURL: "http://ds.test", PreviewURL: "http://ds.test/", Bucket: "bucket", Secret: "test"})
	b.now = func() time.Time { return now }
	handler := (&API{Blobs: b}).Handler()
	check := func(url string, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != code {
			t.Fatalf("got %d want %d", w.Code, code)
		}
		if code == 200 && (w.Body.String() != "image" || w.Header().Get("Content-Length") != "5" || w.Header().Get("Content-Type") != "image/jpeg") {
			t.Fatal("bad preview")
		}
	}
	for _, k := range []string{"1", "2"} {
		u := b.GetURL("relation/123/"+k, time.Hour)
		if len(u) > 255 {
			t.Fatal("preview URL too long")
		}
		check(u, 200)
		check(strings.Replace(u, "/123/", "/124/", 1), 403)
		now = now.Add(time.Hour)
		check(u, 403)
	}
	check(b.GetURL("relation/123/5", time.Hour), 404)
	cu := b.GetURL("comment/abcdef0123456789", time.Hour)
	if len(cu) > 255 || !strings.Contains(cu, "/preview/") {
		t.Fatalf("bad comment preview url %q", cu)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", cu, nil))
	if w.Code != 200 || w.Body.String() != "image" {
		t.Fatalf("comment preview: %d %q", w.Code, w.Body.String())
	}
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, httptest.NewRequest("GET", strings.Replace(cu, "abcdef0123456789", "0000000000000000", 1), nil))
	if w2.Code != 403 {
		t.Fatalf("tampered comment preview: %d", w2.Code)
	}
	wu := b.GetURL("world/wm_0123456789abcdef", time.Hour)
	if len(wu) > 255 || !strings.Contains(wu, "/preview/") {
		t.Fatalf("bad world preview url %q", wu)
	}
	check(wu, 200)
	check(strings.Replace(wu, "wm_0123456789abcdef", "wm_0000000000000000", 1), 403)
	check(b.GetURL("world/bad.id", time.Hour), 404)
	if count != 4 {
		t.Fatalf("upstream requests %d", count)
	}
	if !strings.Contains(b.GetURL("course/123.bcd", time.Hour), "X-Amz-Signature=") {
		t.Fatal("body must stay on S3")
	}
	b.cfg.PreviewURL = ""
	if !strings.Contains(b.GetURL("relation/123/1", time.Hour), "X-Amz-Signature=") {
		t.Fatal("missing fallback")
	}
}
