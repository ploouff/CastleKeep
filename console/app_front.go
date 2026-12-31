//go:build !js

package main

// The website's front page: what Castlekeep is, for someone who has no wallet
// in this browser yet. web/front.html goes into the wallet's page as a
// template, and web/boot.js shows it before the sign-in box. The extension
// has none. Not in the browser build, which would only grow by the pictures.

import (
	"embed"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"castlekeep-console/basics"
)

//go:embed web/front.html
var frontHTML string

//go:embed web/front-*.webp web/front-link.png web/rob-link.png
var frontPictures embed.FS

// frontHead is what a link to the site says about it, for example in a chat.
// The picture there needs its whole address (frontPicture).
const frontHead = `
<meta name="description" content="Trade from a vault the exchange can't empty. A prototype on test networks: the coins have no value.">
<meta property="og:title" content="Castlekeep">
<meta property="og:description" content="Trade from a vault the exchange can't empty. A prototype on test networks: the coins have no value.">`

func init() {
	withFront = func(page string, r *http.Request) string {
		at := strings.LastIndex(page, "</body>")
		if at < 0 {
			return page
		}
		page = page[:at] + strings.ReplaceAll(frontHTML, "\r\n", "\n") + page[at:]
		return strings.Replace(page, "<title>", strings.TrimPrefix(frontHead, "\n")+frontPicture(r)+"\n<title>", 1)
	}
	frontRoutes = func(mux *http.ServeMux) {
		list, _ := frontPictures.ReadDir("web")
		for _, f := range list {
			b, _ := frontPictures.ReadFile("web/" + f.Name())
			name := f.Name()
			mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "public, max-age=3600")
				w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
				http.ServeContent(w, r, name, time.Time{}, strings.NewReader(string(b)))
			})
		}
	}
}

// frontPicture is the picture a link to the site shows.
func frontPicture(r *http.Request) string {
	return linkPicture(r, "", "front-link.png", "Castlekeep: trade from a vault the exchange can't empty. Test coins only, no real money.")
}

// linkPicture is the picture (1200 x 630) that a link to one of the site's
// pages shows, at the address the page was asked for ("" if that isn't a plain
// name).
func linkPicture(r *http.Request, page, picture, says string) string {
	if r == nil || r.Host == "" {
		return ""
	}
	for i := 0; i < len(r.Host); i++ {
		if c := r.Host[i]; !basics.IsLetter(c) && !basics.IsDigit(c) && !strings.ContainsRune(".-:[]", rune(c)) {
			return ""
		}
	}
	site := "http://" + r.Host
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" { // (Caddy in front)
		site = "https://" + r.Host
	}
	return fmt.Sprintf(`
<meta property="og:type" content="website">
<meta property="og:url" content="%[1]s/%[2]s">
<meta property="og:image" content="%[1]s/%[3]s">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta property="og:image:alt" content="%[4]s">
<meta name="twitter:card" content="summary_large_image">`, site, page, picture, says)
}
