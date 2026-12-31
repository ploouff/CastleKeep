package door

// Which web pages may use the programs on this computer, and what those pages
// themselves may do.
//
// The wallet, the exchange, the watchtower and the chains program answer on
// 127.0.0.1 without asking who is calling. Any website open in the same browser
// can send requests there too: without a check, one could have told the wallet
// to send its coins away. So (OwnPages):
//
//   - A request must be addressed to this computer (127.0.0.1, localhost). A
//     website can give its own name this computer's address; that name is then
//     in the request.
//   - A request a browser says comes from another page is refused. Programs
//     don't say, and are let through as before.
//
// On a shared server (-shared) the programs are behind the web server under
// its name, and requests are signed or carry a token instead (exchange/shared.go).
//
// ServePage adds a content security policy: only the scripts that are in the
// page as we made it run, so text that finds a way into the page can't become
// a program there. That matters most in the browser wallet, whose page holds
// the keys.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"

	http "castlekeep-console/nethttp"
)

// ThisComputer: a Host header (or an Origin's host) that means this computer.
func ThisComputer(host string) bool {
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

// OwnPages refuses what other websites send to a program on this computer.
func OwnPages(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ThisComputer(r.Host) {
			WriteErr(w, http.StatusForbidden, "This program only answers at this computer's own address (127.0.0.1 or localhost).")
			return
		}
		if fromElsewhere(r) {
			WriteErr(w, http.StatusForbidden, "That came from another website, so it was refused.")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// OwnPagesUnless is OwnPages, except on a shared server.
func OwnPagesUnless(shared bool, h http.Handler) http.Handler {
	if shared {
		return h
	}
	return OwnPages(h)
}

// ------------------------------------------------------------------ the page

// InlineScripts are the scripts written in a page.
func InlineScripts(page string) (out []string) {
	for {
		_, rest, ok := strings.Cut(page, "<script>")
		in, rest, end := strings.Cut(rest, "</script>")
		if !ok || !end {
			return out
		}
		out, page = append(out, in), rest
	}
}

// PagePolicy is the content security policy for one of our pages: its own
// inline scripts by their hash, and nothing from other sites. The browser
// wallet's page (boot.js) also runs the wallet's program and asks the public
// test networks' nodes, whose addresses the server gives it.
func PagePolicy(page string) string {
	return string(pagePolicies.Get(page, func() []byte { return []byte(policyFor(page)) }))
}

func policyFor(page string) string {
	scripts, connect := "'self'", "'self'"
	for _, s := range InlineScripts(page) {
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

// PageHeaders: no other site may show our pages in a frame, hold on to their
// window, or learn their address (the operator's has a token in it); browsers
// don't guess at their type, don't let them use what they never need, and come
// back only over HTTPS once they've been here over HTTPS.
func PageHeaders(h http.Header, r *http.Request) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), hid=(), midi=(), display-capture=()")
	if r.Header.Get("X-Forwarded-Proto") == "https" { // (Caddy in front)
		h.Set("Strict-Transport-Security", "max-age=15552000") // half a year; only this name, not the ones under it
	}
}

// ServePage writes one of our pages.
func ServePage(w http.ResponseWriter, r *http.Request, page string) {
	h := w.Header()
	PageHeaders(h, r)
	h.Set("Content-Security-Policy", PagePolicy(page))
	ServeText(w, r, "text/html; charset=utf-8", page)
}

// FewTexts keeps what was worked out for the texts this program serves, by the
// text. There are only a few; with more (one page has the address it was asked
// at in it) it starts afresh.
type FewTexts struct {
	mu sync.Mutex
	M  map[[32]byte][]byte
}

func (f *FewTexts) Get(text string, work func() []byte) []byte {
	sum := sha256.Sum256([]byte(text))
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.M[sum]
	if !ok {
		if len(f.M) >= 20 || f.M == nil {
			f.M = map[[32]byte][]byte{}
		}
		b = work()
		f.M[sum] = b
	}
	return b
}

var squeezed, pagePolicies FewTexts

// ServeText writes a page or a script: compressed if the browser takes that,
// and not at all if it still has this very text from its last visit.
func ServeText(w http.ResponseWriter, r *http.Request, kind, text string) {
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
	w.Write(squeezed.Get(text, func() []byte {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		io.WriteString(zw, text)
		zw.Close()
		return buf.Bytes()
	}))
}

func WriteJSON(w http.ResponseWriter, v any) {
	JSONHead(w)
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

// JSONHead says that an answer is data, and not to be opened as a page
// whatever is in it.
func JSONHead(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
