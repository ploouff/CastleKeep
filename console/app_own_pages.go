package main

// Which web pages may use the programs on this computer, and what those pages
// themselves may do.
//
// The wallet, the exchange, the watchtower and the chains program answer on
// 127.0.0.1 without asking who is calling. Any website open in the same browser
// can send requests there too: without a check, one could have told the wallet
// to send its coins away. So (ownPages):
//
//   - A request must be addressed to this computer (127.0.0.1, localhost). A
//     website can give its own name this computer's address; that name is then
//     in the request.
//   - A request a browser says comes from another page is refused. Programs
//     don't say, and are let through as before.
//
// On a shared server (-shared) the programs are behind the web server under
// its name, and requests are signed or carry a token instead (app_shared.go).
//
// servePage adds a content security policy: only the scripts that are in the
// page as we made it run, so text that finds a way into the page can't become
// a program there. That matters most in the browser wallet, whose page holds
// the keys.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
)

// thisComputer: a Host header (or an Origin's host) that means this computer.
func thisComputer(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fromElsewhere: a browser sent this for a page that isn't one of ours.
func fromElsewhere(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || !strings.EqualFold(u.Host, r.Host) {
			return true // (also "null": a file, or a page that hides who it is)
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none": // (none: typed into the address bar)
		return false
	}
	// Another page may link to ours, but that's all.
	return r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Method != http.MethodGet
}

// ownPages refuses what other websites send to a program on this computer.
func ownPages(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !thisComputer(r.Host) {
			writeErr(w, http.StatusForbidden, "This program only answers at this computer's own address (127.0.0.1 or localhost).")
			return
		}
		if fromElsewhere(r) {
			writeErr(w, http.StatusForbidden, "That came from another website, so it was refused.")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ownPagesUnless is ownPages, except on a shared server.
func ownPagesUnless(shared bool, h http.Handler) http.Handler {
	if shared {
		return h
	}
	return ownPages(h)
}

// ownPagesOrExtension is ownPagesUnless for the web program (app_extension.go).
func ownPagesOrExtension(shared bool, h http.Handler) http.Handler {
	if shared {
		return h
	}
	return ownPagesAnd(extensionOrigin(), h)
}

// ------------------------------------------------------------------ the page

// inlineScripts are the scripts written in a page.
func inlineScripts(page string) (out []string) {
	for {
		_, rest, ok := strings.Cut(page, "<script>")
		in, rest, end := strings.Cut(rest, "</script>")
		if !ok || !end {
			return out
		}
		out, page = append(out, in), rest
	}
}

// pagePolicy is the content security policy for one of our pages: its own
// inline scripts by their hash, and nothing from other sites. The browser
// wallet's page (boot.js) also runs the wallet's program and asks the public
// test networks' nodes, whose addresses the server gives it.
func pagePolicy(page string) string {
	return string(pagePolicies.get(page, func() []byte { return []byte(policyFor(page)) }))
}

func policyFor(page string) string {
	scripts, connect := "'self'", "'self'"
	for _, s := range inlineScripts(page) {
		h := sha256.Sum256([]byte(strings.ReplaceAll(s, "\r\n", "\n"))) // (as the browser reads it)
		scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
	}
	if strings.Contains(page, `<script src="boot.js">`) {
		scripts += " 'wasm-unsafe-eval'"
		connect += " https: http://127.0.0.1:* http://localhost:*"
	}
	if strings.Contains(page, `<script src="rob.js">`) { // (its program asks nobody anything)
		scripts += " 'wasm-unsafe-eval'"
	}
	return "default-src 'self'; script-src " + scripts + "; connect-src " + connect +
		"; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

// pageHeaders: no other site may show our pages in a frame, hold on to their
// window, or learn their address (the operator's has a token in it); browsers
// don't guess at their type, don't let them use what they never need, and come
// back only over HTTPS once they've been here over HTTPS.
func pageHeaders(h http.Header, r *http.Request) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), hid=(), midi=(), display-capture=()")
	if r.Header.Get("X-Forwarded-Proto") == "https" { // (Caddy in front)
		h.Set("Strict-Transport-Security", "max-age=15552000") // half a year; only this name, not the ones under it
	}
}

// servePage writes one of our pages.
func servePage(w http.ResponseWriter, r *http.Request, page string) {
	h := w.Header()
	pageHeaders(h, r)
	h.Set("Content-Security-Policy", pagePolicy(page))
	serveText(w, r, "text/html; charset=utf-8", page)
}

// fewTexts keeps what was worked out for the texts this program serves, by the
// text. There are only a few; with more (one page has the address it was asked
// at in it) it starts afresh.
type fewTexts struct {
	mu sync.Mutex
	m  map[[32]byte][]byte
}

func (f *fewTexts) get(text string, work func() []byte) []byte {
	sum := sha256.Sum256([]byte(text))
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.m[sum]
	if !ok {
		if len(f.m) >= 20 || f.m == nil {
			f.m = map[[32]byte][]byte{}
		}
		b = work()
		f.m[sum] = b
	}
	return b
}

var squeezed, pagePolicies fewTexts

// serveText writes a page or a script: compressed if the browser takes that,
// and not at all if it still has this very text from its last visit.
func serveText(w http.ResponseWriter, r *http.Request, kind, text string) {
	sum := sha256.Sum256([]byte(text))
	h, tag := w.Header(), `W/"`+hex.EncodeToString(sum[:12])+`"`
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "no-cache") // (it asks each time)
	h.Set("ETag", tag)
	h.Set("Vary", "Accept-Encoding")
	for _, t := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		if strings.TrimSpace(t) == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		io.WriteString(w, text)
		return
	}
	h.Set("Content-Encoding", "gzip")
	w.Write(squeezed.get(text, func() []byte {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		io.WriteString(zw, text)
		zw.Close()
		return buf.Bytes()
	}))
}
