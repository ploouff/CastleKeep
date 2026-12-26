package main

// Announcements (separate programs + browser wallet): the exchange's operator
// writes a short message on the admin page's Overview, and every wallet using
// that exchange shows it at the top of its page until its owner closes it.
// There's one at a time: posting another replaces it. It's plain text, public
// (/v1/announce, unsigned) and saved with the exchange. Test networks only.

import (
	http "castlekeep-console/nethttp"
	"strings"
	"time"
)

const (
	announcePath = "/v1/announce"
	announceMost = 400 // characters
)

// Announcement is the exchange's message now; ID 0: none.
type Announcement struct {
	ID   int64 // when it was posted (UnixMilli), so each one is shown once
	Text string
}

type AnnounceSetReq struct{ Text string } // "" takes it down

func (x *Exchange) announceSet(r AnnounceSetReq) (empty, error) {
	text := strings.Map(func(c rune) rune {
		if c < ' ' && c != '\n' || c == 0x7f || c >= 0x202a && c <= 0x202e || c >= 0x2066 && c <= 0x2069 { // (nor marks that turn text round)
			return -1
		}
		return c
	}, strings.ReplaceAll(strings.TrimSpace(r.Text), "\r\n", "\n"))
	if n := len([]rune(text)); n > announceMost {
		return empty{}, userErr("Keep it to %d characters (it has %d).", announceMost, n)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if text == "" {
		x.notice = nil
		return empty{}, nil
	}
	id := time.Now().UnixMilli()
	if x.notice != nil {
		id = max(id, x.notice.ID+1)
	}
	x.notice = &Announcement{id, text}
	return empty{}, nil
}

func (x *Exchange) announced(empty) (Announcement, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.notice == nil {
		return Announcement{}, nil
	}
	return *x.notice, nil
}

// AnnounceView is one exchange's message on the wallet's page.
type AnnounceView struct {
	Key, Name string // the exchange
	Announcement
}

// Announcements are the messages of the exchanges the wallet uses. One that
// doesn't answer, or is older and has none, is left out.
func (w *Wallet) Announcements() []AnnounceView {
	out := []AnnounceView{}
	for _, e := range w.first().everywhere() {
		var a Announcement
		if e.look(announcePath, empty{}, &a) != nil || a.ID <= 0 || strings.TrimSpace(a.Text) == "" {
			continue
		}
		if r := []rune(a.Text); len(r) > announceMost {
			a.Text = string(r[:announceMost]) + "…"
		}
		out = append(out, AnnounceView{e.key, e.about().Name, a})
	}
	return out
}

// announceAPI is the page's /api/announce.
func announceAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) { writeJSON(rw, w.Announcements()) }
}
