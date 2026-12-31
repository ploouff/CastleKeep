package door

// Refused lately: what the exchange and the watchtower turned away that could
// be someone trying something, for the operator's pages ("Refused lately" on
// the exchange's admin page and on the watchtower's page).
//
// Most of it is harmless: a mistyped password, a tab still open with an old
// link, a computer whose clock is wrong. A long row of them from one address,
// or for one account, isn't. What counts: a wrong (or no) admin link, wrong
// passwords, codes and recovery codes, signatures that don't check out, the
// same request sent twice, asking for someone else's account, vault or wallet,
// and going over the limits (door/limits.go).
//
// A refusal that counts is an error made with odd: handle, authedH, AdminOnly
// and PerAddress pass it on to the list through the ResponseWriter that
// WatchOdd gives them. The same thing from the same address goes on one line
// with a count, so one address can't push the others off the list. Passwords,
// codes and links are never written down. The list holds addresses, so it stays
// in memory (it's empty again after a restart); the program's output, which the
// server's log keeps, gets a short line too, but not one for each, and only
// with the first part of the address.
//
// Test networks only. Not audited.

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
)

const (
	OddKeep  = 200              // lines kept
	OddGap   = 10 * time.Minute // the same thing after a longer quiet time gets a new line
	OddNames = 4                // accounts named on a line; the others are counted
	oddPrint = 30               // lines the program's output gets in OddGap
	OddShown = 50               // lines the pages show
)

// What was tried, in the page's words.
const (
	OddNoLink    = "Opened the operator's page without its link"
	OddWrongLink = "Tried a wrong admin link"
	OddPassword  = "Wrong password"
	OddCode      = "Wrong code from an authenticator app"
	OddRecovery  = "Wrong recovery code"
	OddWaiting   = "Kept trying an account that waits after wrong tries"
	OddNoUser    = "A username that isn't there"
	OddSignature = "A signature that doesn't check out"
	OddTwice     = "The same request sent twice"
	OddTime      = "A request with a wrong time"
	OddOther     = "Asked for someone else's account, vault or wallet"
	OddMany      = "Too many requests"
	oddNew       = "Too many new accounts"
	OddNode      = "Asked the node for something it doesn't pass on"
)

// oddErr is a refusal the operator's list should show.
type oddErr struct {
	error
	kind, who string
}

func (e oddErr) Unwrap() error { return e.error }

// Odd marks err for the list: what was tried, and the account it was about
// ("" if none). The other side sees err as it was.
func Odd(kind, who string, err error) error {
	if err == nil {
		return nil
	}
	return oddErr{err, kind, who}
}

// OddView is one line of the list.
type OddView struct {
	What        string
	Who         []string `json:",omitempty"` // accounts it was about, the first few
	More        int      `json:",omitempty"` // how many others
	From        string   // the address; "" = this computer
	First, Last int64    // Unix seconds
	Times       int
}

// OddLog is one program's list. The zero value is ready, and a nil one keeps
// nothing.
type OddLog struct {
	Name string // the program, for its output

	mu      sync.Mutex
	list    []*oddLine
	printed []time.Time // when the output got a line lately
}

type oddLine struct {
	OddView
	names map[string]bool
}

func (l *OddLog) Note(kind, who, from string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var at *oddLine
	for _, o := range l.list {
		if o.What == kind && o.From == from && now.Sub(time.Unix(o.Last, 0)) < OddGap {
			at = o
		}
	}
	if at == nil {
		at = &oddLine{OddView: OddView{What: kind, From: from, First: now.Unix()}, names: map[string]bool{}}
		if len(l.list) >= OddKeep {
			// One from days ago goes, or the one with the fewest tries: many
			// addresses that each try once can't push a long row off the list.
			old, day := 0, now.Add(-24*time.Hour).Unix()
			for i, o := range l.list {
				a, b := o, l.list[old]
				if a.Last < day && a.Last < b.Last || b.Last >= day && (a.Times < b.Times || a.Times == b.Times && a.Last < b.Last) {
					old = i
				}
			}
			l.list = append(l.list[:old], l.list[old+1:]...)
		}
		l.list = append(l.list, at)
	}
	at.Last = now.Unix()
	at.Times++
	if who != "" && !at.names[who] && len(at.names) < 1000 {
		at.names[who] = true
		if len(at.Who) < OddNames {
			at.Who = append(at.Who, who)
		} else {
			at.More++
		}
	}
	l.print(at, now)
}

// print writes a line to the program's output for the 1st, 10th, 100th...
// time, and at most oddPrint in OddGap.
func (l *OddLog) print(o *oddLine, now time.Time) {
	n := o.Times
	for n >= 10 && n%10 == 0 {
		n /= 10
	}
	for len(l.printed) > 0 && now.Sub(l.printed[0]) > OddGap {
		l.printed = l.printed[1:]
	}
	if n != 1 || l.Name == "" || len(l.printed) >= oddPrint {
		return
	}
	l.printed = append(l.printed, now)
	v := o.OddView
	v.From = PartOf(v.From)
	fmt.Println(l.Name + " refused: " + v.Text())
}

// PartOf is an address without the part that says which computer it is there:
// 203.0.113.x, or the first 48 bits.
func PartOf(addr string) string {
	host, _, _ := strings.Cut(addr, "/")
	ip := net.ParseIP(host)
	if ip == nil {
		return addr
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.x", v4[0], v4[1], v4[2])
	}
	return ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

// Text is a line in words.
func (o OddView) Text() string {
	s := o.What
	if len(o.Who) > 0 {
		s += " (" + strings.Join(o.Who, ", ")
		if o.More > 0 {
			s += fmt.Sprintf(" and %d more", o.More)
		}
		s += ")"
	}
	if o.Times > 1 {
		s += fmt.Sprintf(", %d times", o.Times)
	}
	if o.From == "" {
		return s + ", from this computer"
	}
	return s + ", from " + o.From
}

// View is the newest lines, newest first.
func (l *OddLog) View(most int) []OddView {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]OddView, 0, len(l.list))
	for _, o := range l.list {
		v := o.OddView
		v.Who = append([]string(nil), o.Who...)
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Last > out[j].Last })
	return out[:min(most, len(out))]
}

// lately counts tries of these kinds on lines that were busy in the last hour.
func (l *OddLog) lately(now time.Time, kinds ...string) int {
	n := 0
	for _, o := range l.View(OddKeep) {
		for _, k := range kinds {
			if o.What == k && now.Sub(time.Unix(o.Last, 0)) < time.Hour {
				n += o.Times
			}
		}
	}
	return n
}

// OddMuch is how many wrong tries in an hour make a warning (health/tell.go).
const OddMuch = 30

// Warnings: rows of tries that look like someone means it.
func (l *OddLog) Warnings(now time.Time) []basics.Warn {
	var out []basics.Warn
	if n := l.lately(now, OddWrongLink); n >= OddMuch {
		out = append(out, basics.Warn{Key: "wrong link", Text: fmt.Sprintf("%d tries with a wrong admin link in the last hour. (A tab still open with an old link does this too.)", n)})
	}
	if n := l.lately(now, OddPassword, OddCode, OddRecovery, OddWaiting); n >= OddMuch {
		out = append(out, basics.Warn{Key: "wrong password", Text: fmt.Sprintf("%d wrong passwords or codes in the last hour: someone may be guessing. Accounts wait longer after each wrong try.", n)})
	}
	return out
}

// ------------------------------------------------------------------ between the handlers and the list

type oddWriter struct {
	http.ResponseWriter
	log  *OddLog
	from string
}

// WatchOdd gives h's requests a way to put refusals on the list.
func WatchOdd(l *OddLog, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(oddWriter{w, l, AddrOf(r)}, r)
	})
}

// NoteOdd puts err on the list if it's marked for it (odd).
func NoteOdd(w http.ResponseWriter, err error) {
	var o oddErr
	if ow, ok := w.(oddWriter); ok && errors.As(err, &o) {
		ow.log.Note(o.kind, o.who, ow.from, time.Now())
	}
}

// ------------------------------------------------------------------ a new admin link

// NewLinkResp holds the token of the new link (the page goes there by itself).
type NewLinkResp struct{ Token string }

// NewLink replaces an admin token, so a link that leaked stops working. save
// says what went wrong, if anything: then the old link stays. (The program's
// lock is held.)
func NewLink(shared bool, token *string, save func() string) (NewLinkResp, error) {
	if !shared {
		return NewLinkResp{}, basics.UserErr("This page has no secret link: on this computer it opens without one.")
	}
	was := *token
	*token = basics.NewToken()
	if why := save(); why != "" {
		*token = was
		return NewLinkResp{}, basics.UserErr("Couldn't save the new link, so the old one still works: %s", why)
	}
	return NewLinkResp{*token}, nil
}
