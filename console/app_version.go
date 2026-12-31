package main

// The page's version, so a page left open notices an update and offers a
// reload (web/page/live.js: the "Castlekeep was updated" bar). The page is served with
// its version in <meta name="ck-version">, and asks /version every few
// minutes, when its tab is shown again and when it reconnects after losing
// contact. Another answer means the program serving it has changed since.
//
//   - The browser wallet (go run . web): the build stamp of the wallet it
//     serves (sourceStamp in app_web.go: the Go files, the pages, Go's
//     version), so an update that changes only the wallet's Go code counts
//     too. While the wallet is being built again /version answers 503, so open
//     pages say so only once the new one can be loaded.
//   - The one-program console and the separate wallet program: a hash of the
//     page built into the program. The program itself is already the new one
//     after a restart; only the page open in the browser is old.

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"

	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/web"
)

// VersionResp is /version's answer.
type VersionResp struct {
	Version string
	Source  string `json:",omitempty"` // the browser wallet's sources (sourceID, app_web.go)
}

var pageVer = sync.OnceValue(func() string {
	h := sha256.Sum256([]byte(web.Page("index.html")))
	return hex.EncodeToString(h[:8])
})

// pageVersion is the version of the page built into this program.
func pageVersion() string { return pageVer() }

// shortStamp: the first 16 letters of a build stamp are plenty to tell two apart.
func shortStamp(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 16 {
		s = s[:16]
	}
	return s
}

// withVersion puts version v (and extra, if any) at the top of the page's head.
func withVersion(page, v, extra string) string {
	return strings.Replace(page, "<head>", "<head>\n<meta name=\"ck-version\" content=\""+v+"\">"+extra, 1)
}

// versionHandler answers /version with v(), or 503 while there is none.
func versionHandler(v, source func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		s := v()
		if s == "" {
			http.Error(w, "No version yet: the page is being prepared.", http.StatusServiceUnavailable)
			return
		}
		r := VersionResp{Version: s}
		if source != nil {
			r.Source = source()
		}
		door.WriteJSON(w, r)
	}
}
