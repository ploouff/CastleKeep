package wallet

import (
	"strings"

	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

// AnnounceView is one exchange's message on the wallet's page.
type AnnounceView struct {
	Key, Name string // the exchange
	talk.Announcement
}

// Announcements are the messages of the exchanges the wallet uses. One that
// doesn't answer, or is older and has none, is left out.
func (w *Wallet) Announcements() []AnnounceView {
	out := []AnnounceView{}
	for _, e := range w.First().Everywhere() {
		var a talk.Announcement
		if e.Look(talk.AnnouncePath, talk.Empty{}, &a) != nil || a.ID <= 0 || strings.TrimSpace(a.Text) == "" {
			continue
		}
		if r := []rune(a.Text); len(r) > talk.AnnounceMost {
			a.Text = string(r[:talk.AnnounceMost]) + "…"
		}
		out = append(out, AnnounceView{e.Key, e.About().Name, a})
	}
	return out
}

// AnnounceAPI is the page's /api/announce.
func AnnounceAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) { door.WriteJSON(rw, w.Announcements()) }
}
