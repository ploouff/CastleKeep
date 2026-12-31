//go:build !js

package main

// The website's plain pages: /privacy (what the server keeps about people),
// /terms and /licences (other people's code inside Castlekeep, whose licences
// want their text to go along: web/licences.txt, which is also in the browser
// extension). Who runs the server is typed on the exchange's admin page
// (exchange/announce.go).
//
// The privacy page says what the programs do. When one of them starts to keep
// something new about people, or for longer, change the page too, with its
// date (TestPapers holds some of it against the code).

import (
	"html"
	"net/http"
	"strings"

	"castlekeep-console/door"
	"castlekeep-console/web"
)

// paperPages are the pages by their path.
var paperPages = func() map[string]string {
	page := func(title, about, body string) string {
		return strings.NewReplacer("{{TITLE}}", title, "{{ABOUT}}", about, "{{BODY}}", body).Replace(web.Page("paper.html"))
	}
	return map[string]string{
		"/privacy":  page("Privacy", "What this Castlekeep server keeps about you, who else sees something, and how to take it away.", web.Page("privacy.html")),
		"/terms":    page("Terms", "The terms for using this Castlekeep server. Test networks only: the coins have no value.", web.Page("terms.html")),
		"/licences": page("Licences", "Other people's code inside Castlekeep, and its licences.", licencesBody()),
	}
}()

// licencesBody lists the parts of licences.txt.
func licencesBody() string {
	var b strings.Builder
	b.WriteString("<h1>Licences</h1>\n<p class=\"lede\">Castlekeep is built on other people's work. These are the parts inside it, each with its licence.</p>\n")
	for _, p := range strings.Split(web.Page("licences.txt"), "\n==== ")[1:] {
		name, text, _ := strings.Cut(p, "\n")
		b.WriteString("<details><summary>" + html.EscapeString(name) + "</summary><pre>" + html.EscapeString(strings.TrimSpace(text)) + "</pre></details>\n")
	}
	b.WriteString("<p style=\"margin-top:20px\">The names and logos of the coins and networks belong to their owners, and only show which coin is meant. The pictures of Castlekeep were taken from Castlekeep.</p>")
	return b.String()
}

func paperRoutes(mux *http.ServeMux) {
	for path, page := range paperPages {
		page := page
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			door.ServePage(w, r, page)
		})
	}
}
