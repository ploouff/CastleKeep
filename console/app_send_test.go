//go:build !js

package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/door"
)

// TestPageSentOnce: the page and the wallet travel compressed, the page only
// when it's new, and the wallet is kept by its version.
func TestPageSentOnce(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{wasmFile, loaderFile} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n+strings.Repeat(" ", 5000)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := gzipFile(filepath.Join(dir, n), filepath.Join(dir, n+".gz")); err != nil {
			t.Fatal(err)
		}
	}
	a := &webApp{dir: dir, built: true, stamp: "abc123"}
	h, err := a.handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, head ...string) (*http.Response, string) {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		for i := 0; i < len(head); i += 2 {
			r.Header.Set(head[i], head[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		res := rec.Result()
		var body io.Reader = res.Body
		if res.Header.Get("Content-Encoding") == "gzip" {
			if body, err = gzip.NewReader(body); err != nil {
				t.Fatal(err)
			}
		}
		b, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		return res, string(b)
	}
	for _, path := range []string{"/", "/boot.js"} {
		plain, was := get(path)
		small, now := get(path, "Accept-Encoding", "gzip, br")
		tag := small.Header.Get("ETag")
		if small.Header.Get("Content-Encoding") != "gzip" || now != was || tag == "" || tag != plain.Header.Get("ETag") || small.Header.Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %v, the same text: %v", path, small.Header, now == was)
		}
		again, none := get(path, "Accept-Encoding", "gzip", "If-None-Match", `"x", `+tag)
		if again.StatusCode != http.StatusNotModified || none != "" || again.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s again: %d with %d bytes", path, again.StatusCode, len(none))
		}
		if other, b := get(path, "If-None-Match", `W/"0123"`); other.StatusCode != http.StatusOK || b != was {
			t.Fatalf("%s instead of another one: %d", path, other.StatusCode)
		}
	}
	page, text := get("/")
	if page.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("no policy")
	}
	for _, n := range []string{wasmFile, loaderFile} {
		if !strings.Contains(text, `<link rel="preload" href="`+n+`?v=abc123"`) {
			t.Fatalf("the page doesn't say which %s it wants", n)
		}
		for query, want := range map[string]string{"": "no-cache", "?v=old": "no-cache", "?v=abc123": "public, max-age=31536000, immutable"} {
			res, b := get("/"+n+query, "Accept-Encoding", "gzip")
			if got := res.Header.Get("Cache-Control"); got != want || res.Header.Get("Content-Encoding") != "gzip" || !strings.HasPrefix(b, n) {
				t.Fatalf("%s%s: %v", n, query, res.Header)
			}
		}
	}
	a.built = false
	if res, _ := get("/" + wasmFile + "?v=abc123"); res.StatusCode != http.StatusServiceUnavailable || strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("not built yet: %d %v", res.StatusCode, res.Header)
	}
	if res, _ := get("/"); res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("ETag") != "" {
		t.Fatalf("the page before that: %d %v", res.StatusCode, res.Header)
	}

	var f door.FewTexts
	n := 0
	for i := 0; i < 100; i++ {
		f.Get(time.Unix(int64(i), 0).String(), func() []byte { n++; return nil })
	}
	if n != 100 || len(f.M) > 20 {
		t.Fatalf("it keeps %d texts", len(f.M))
	}
}
