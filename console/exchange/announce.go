package exchange

// Announcements (separate programs + browser wallet): the exchange's operator
// writes a short message on the admin page's Overview, and every wallet using
// that exchange shows it at the top of its page until its owner closes it.
// There's one at a time: posting another replaces it. It's plain text, public
// (/v1/announce, unsigned) and saved with the exchange.
//
// Under it the operator says who runs the server and how to reach them, which
// the privacy page and the terms show (web/paper.html, from /v1/about). Empty
// until then: nothing is made up. Test networks only.

import (
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

type AnnounceSetReq struct{ Text string } // "" takes it down

// operatorText is a text the operator typed for everyone, at most most
// characters: nothing but text, without marks that turn it round.
func operatorText(s string, most int) (string, error) {
	text := strings.Map(func(c rune) rune {
		if c < ' ' && c != '\n' || c == 0x7f || c >= 0x202a && c <= 0x202e || c >= 0x2066 && c <= 0x2069 {
			return -1
		}
		return c
	}, strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n"))
	if n := len([]rune(text)); n > most {
		return "", basics.UserErr("Keep it to %d characters (it has %d).", most, n)
	}
	return text, nil
}

// ContactSetReq says who runs the server and how to reach them; "" is nobody.
type ContactSetReq struct{ Text string }

func (x *Exchange) ContactSet(r ContactSetReq) (talk.Empty, error) {
	text, err := operatorText(strings.ReplaceAll(r.Text, "\n", " "), talk.ContactMost)
	if err != nil {
		return talk.Empty{}, err
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.contact = text
	x.Save()
	return talk.Empty{}, nil
}

func (x *Exchange) AnnounceSet(r AnnounceSetReq) (talk.Empty, error) {
	text, err := operatorText(r.Text, talk.AnnounceMost)
	if err != nil {
		return talk.Empty{}, err
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if text == "" {
		x.notice = nil
		return talk.Empty{}, nil
	}
	id := time.Now().UnixMilli()
	if x.notice != nil {
		id = max(id, x.notice.ID+1)
	}
	x.notice = &talk.Announcement{ID: id, Text: text}
	return talk.Empty{}, nil
}

func (x *Exchange) announced(talk.Empty) (talk.Announcement, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if x.notice == nil {
		return talk.Announcement{}, nil
	}
	return *x.notice, nil
}
