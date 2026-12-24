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
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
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

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

var pagePolicies sync.Map // page text -> its policy

// pagePolicy is the content security policy for one of our pages: its own
// inline scripts by their hash, and nothing from other sites. The browser
// wallet's page (boot.js) also runs the wallet's program and asks the public
// test networks' nodes, whose addresses the server gives it.
func pagePolicy(page string) string {
	if p, ok := pagePolicies.Load(page); ok {
		return p.(string)
	}
	scripts, connect := "'self'", "'self'"
	for _, m := range inlineScript.FindAllStringSubmatch(page, -1) {
		h := sha256.Sum256([]byte(strings.ReplaceAll(m[1], "\r\n", "\n"))) // (as the browser reads it)
		scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
	}
	if strings.Contains(page, `<script src="boot.js">`) {
		scripts += " 'wasm-unsafe-eval'"
		connect += " https: http://127.0.0.1:* http://localhost:*"
	}
	p := "default-src 'self'; script-src " + scripts + "; connect-src " + connect +
		"; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	pagePolicies.Store(page, p)
	return p
}

// pageHeaders: no other site may show our pages in a frame, guess at their
// type, or learn their address (the operator's has a token in it).
func pageHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
}

// servePage writes one of our pages.
func servePage(w http.ResponseWriter, page string) {
	h := w.Header()
	pageHeaders(h)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Security-Policy", pagePolicy(page))
	io.WriteString(w, page)
}
