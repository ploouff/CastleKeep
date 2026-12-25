//go:build !js

package main

// The website's front page: what Castlekeep is, for someone who has no wallet
// in this browser yet. web/front.html goes into the wallet's page as a
// template, and web/boot.js shows it before the sign-in box. The extension
// has none. Not in the browser build, which would only grow by the pictures.

import (
	"embed"
	"net/http"
	"strings"
	"time"
)

//go:embed web/front.html
var frontHTML string

//go:embed web/front-*.webp
var frontPictures embed.FS

// frontHead is what a link to the site says about it, for example in a chat.
const frontHead = `
<meta name="description" content="Trade from a vault the exchange can't empty. A prototype on test networks: the coins have no value.">
<meta property="og:title" content="Castlekeep">
<meta property="og:description" content="Trade from a vault the exchange can't empty. A prototype on test networks: the coins have no value.">`

func init() {
	withFront = func(page string) string {
		at := strings.LastIndex(page, "</body>")
		if at < 0 {
			return page
		}
		page = page[:at] + strings.ReplaceAll(frontHTML, "\r\n", "\n") + page[at:]
		return strings.Replace(page, "<title>", strings.TrimPrefix(frontHead, "\n")+"\n<title>", 1)
	}
	frontRoutes = func(mux *http.ServeMux) {
		list, _ := frontPictures.ReadDir("web")
		for _, f := range list {
			b, _ := frontPictures.ReadFile("web/" + f.Name())
			name := f.Name()
			mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "public, max-age=3600")
				w.Header().Set("Content-Type", "image/webp")
				http.ServeContent(w, r, name, time.Time{}, strings.NewReader(string(b)))
			})
		}
	}
}
