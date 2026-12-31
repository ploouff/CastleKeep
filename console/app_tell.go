package main

// Telling the operator when something looks wrong, so they needn't keep an
// admin page open: the exchange and the watchtower each look once a minute at
// what their page would warn about (the disk, memory, daily copies, a file
// that can't be saved, a node that doesn't answer, rows of wrong passwords...)
// and send a short message to an address the operator typed on the page.
//
// The address is an https one that takes a posted text: a topic on ntfy
// (https://ntfy.sh/<a name nobody would guess>, with the ntfy app on a phone),
// or a webhook of a Discord or Slack channel. Off until one is set. Whoever
// runs that service sees the messages, so they say what's wrong and nothing
// else: no usernames, accounts, addresses or links.
//
// A warning is sent once it has lasted tellAfter, again each day while it
// lasts, and once more when it's over; at most tellDay messages a day. A
// program or server that is down can't tell anyone: SERVER.md says how to have
// something outside look at it.
//
// Test networks only. Not audited.

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	tellAfter = 2 * time.Minute  // a warning must last this long
	tellAgain = 24 * time.Hour   // and is repeated this often
	tellRetry = 5 * time.Minute  // after a message that didn't get through
	tellStuck = 10 * time.Minute // no finished round for this long: say so
	tellDay   = 20               // messages a day at most
)

// warn is something the operator should look at.
type warn struct {
	Key  string // the same while it lasts, whatever its numbers do
	Text string // for the page
}

func warnTexts(ws []warn) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Text)
	}
	return out
}

// tellText is a warning as it's sent: without what comes after the first ": "
// or a bracket, which may name a file, an address or a node.
func (w warn) tellText() string {
	s, _, cut := strings.Cut(w.Text, ": ")
	if i := strings.Index(s, " ("); i > 0 {
		s, cut = s[:i], true
	}
	if s = strings.TrimSpace(s); cut && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// teller sends one program's messages.
type teller struct {
	mu    sync.Mutex
	name  string // "Castlekeep exchange"
	to    string // the operator's address (saved with the program's file); "" = off
	state map[string]*told
	news  []string // things that happened, to send once
	sent  []time.Time
	last  time.Time // when a message last got through
	next  time.Time // not before this (after one that didn't)
	err   string
}

type told struct {
	first, seen, at time.Time // when it began, was last there, was last told (zero: never)
	text            string
}

// TellView is the page's view of it.
type TellView struct {
	On    bool
	Where string `json:",omitempty"` // which service, without the secret part
	Last  int64  `json:",omitempty"` // when a message last got through
	Err   string `json:",omitempty"`
}

// TellReq sets the address (Op "set", which sends a first message to try it),
// sends another try ("test") or turns it off ("off").
type TellReq struct{ Op, To string }

func (l *teller) addr() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.to
}

func (l *teller) load(to string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.to = to
}

func (l *teller) view() TellView {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := TellView{On: l.to != "", Err: l.err}
	if u, err := url.Parse(l.to); err == nil && l.to != "" {
		v.Where = u.Host
	}
	if !l.last.IsZero() {
		v.Last = l.last.Unix()
	}
	return v
}

// tellHere (tests only) lets messages go to this computer, without https.
var tellHere bool

// tellAddr checks an address the operator typed. (The connection itself is
// checked as well, app_tell_send.go: a name can lead anywhere.)
func tellAddr(s string) (string, error) {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || len(s) > 500 || u.Scheme != "https" && !tellHere {
		return "", userErr("Type an address that starts with https://, for example https://ntfy.sh/ and a name nobody would guess.")
	}
	if len(strings.Trim(u.Path, "/")) < 8 && !tellHere {
		return "", userErr("Use a longer name after the /, at least 8 letters: anyone who guesses it can read the messages.")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && !tellIP(ip) {
		return "", userErr("That address is inside a computer or a private network. Use one on the internet.")
	}
	return s, nil
}

// tellIP: messages only go out to the internet, never to the server itself or
// its private network, whatever a name leads to.
func tellIP(ip net.IP) bool {
	if tellHere {
		return true
	}
	if v4 := ip.To4(); v4 != nil && (v4[0] == 0 || v4[0] == 100 && v4[1]&0xc0 == 64) { // (100.64.0.0/10: networks inside a provider)
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// set handles the page's request; save keeps the address in the program's
// file and says what went wrong, if anything.
func (l *teller) set(r TellReq, save func() string) (TellView, error) {
	switch r.Op {
	case "off":
		l.load("")
	case "set", "test":
		to := l.addr()
		if r.Op == "set" {
			var err error
			if to, err = tellAddr(r.To); err != nil {
				return TellView{}, err
			}
		}
		if to == "" {
			return TellView{}, userErr("Type an address first.")
		}
		if !l.room(time.Now()) {
			return TellView{}, userErr("That's %d messages today, the most it sends in a day.", tellDay)
		}
		if err := l.send(to, "It works: this is where messages go when something looks wrong."); err != nil {
			return TellView{}, userErr("The message didn't get through: %v", err)
		}
		l.load(to)
	default:
		return TellView{}, userErr("Unknown action.")
	}
	if why := save(); why != "" {
		return TellView{}, userErr("Couldn't save it: %s", why)
	}
	return l.view(), nil
}

// room: there may be another message today.
func (l *teller) room(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.sent) > 0 && now.Sub(l.sent[0]) > 24*time.Hour {
		l.sent = l.sent[1:]
	}
	return len(l.sent) < tellDay
}

// send posts one message now (no lock held: it may take a while).
func (l *teller) send(to, text string) error {
	err := tellPost(to, l.title(), text)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if err != nil {
		l.err, l.next = err.Error(), now.Add(tellRetry)
		return err
	}
	l.err, l.last, l.next = "", now, time.Time{}
	l.sent = append(l.sent, now)
	return nil
}

func (l *teller) title() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.name
}

// happened adds something that needn't last to be worth a message.
func (l *teller) happened(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.to != "" && len(l.news) < 10 {
		l.news = append(l.news, text)
	}
}

// round looks at the warnings there are now and sends what's due, in one
// message.
func (l *teller) round(now time.Time, ws []warn) {
	l.mu.Lock()
	if l.to == "" || now.Before(l.next) {
		l.mu.Unlock()
		return
	}
	if l.state == nil {
		l.state = map[string]*told{}
	}
	lines := append([]string(nil), l.news...)
	nNews := len(l.news)
	var due []*told
	for _, w := range ws {
		s := l.state[w.Key]
		if s == nil {
			s = &told{first: now}
			l.state[w.Key] = s
		}
		s.seen, s.text = now, w.tellText()
		if now.Sub(s.first) >= tellAfter && (s.at.IsZero() || now.Sub(s.at) >= tellAgain) {
			lines, due = append(lines, s.text), append(due, s)
		}
	}
	var over []string
	for key, s := range l.state {
		if now.Sub(s.seen) < tellAfter {
			continue
		}
		if !s.at.IsZero() {
			lines = append(lines, "Over now: "+s.text)
		}
		over = append(over, key)
	}
	to := l.to
	l.mu.Unlock()
	if len(lines) > 0 {
		if !l.room(now) || l.send(to, strings.Join(lines, "\n")) != nil {
			return // it all stays due
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.news = l.news[nNews:]
	for _, s := range due {
		s.at = now
	}
	for _, key := range over {
		delete(l.state, key)
	}
}

// tellLoop runs round once a minute.
func tellLoop(who string, round func(time.Time)) {
	for range time.Tick(time.Minute) {
		carryOn("messages from "+who, func() { round(time.Now()) })
	}
}

// stuck is the one warning that's there when a program's rounds don't end any
// more: then nothing else can be asked. beat is when the last one ended.
func stuck(who string, beat int64, now time.Time) []warn {
	if quiet := now.Sub(time.Unix(beat, 0)); beat != 0 && quiet > tellStuck {
		return []warn{{"stuck", fmt.Sprintf("The %s hasn't finished a round of its work for %s. Look at its output, and restart it if it doesn't come back.", who, ago(quiet))}}
	}
	return nil
}

// computerWarnings is what goes wrong around a program: who is "exchange" or
// "watchtower", folder where its files are, daily when its newest daily copy
// was made (zero: none yet), saveErr why it can't save its file.
func computerWarnings(who, folder string, daily time.Time, dailyErr, saveErr string, now time.Time) []warn {
	var out []warn
	if saveErr != "" {
		out = append(out, warn{"save", fmt.Sprintf("The %s can't save its file: %s", who, saveErr)})
	}
	gb := func(b uint64) string { return fmt.Sprintf("%.1f GB", float64(b)/(1<<30)) }
	if free, total, _ := diskSpace(folder); total > 0 && (free < 1<<30 || (free < total/20 && free < 5<<30)) {
		out = append(out, warn{"disk", fmt.Sprintf("The disk is nearly full: %s free of %s. The %s can't save its file without room.", gb(free), gb(total), who)})
	}
	if free, total, _ := sysMemory(); total > 0 && free < total/10 {
		out = append(out, warn{"memory", fmt.Sprintf("The computer is low on memory: %s free of %s.", gb(free), gb(total))})
	}
	switch {
	case dailyErr != "":
		out = append(out, warn{"daily", fmt.Sprintf("The daily copy of the %s's file didn't work: %s", who, dailyErr)})
	case !daily.IsZero() && now.Sub(daily) > 50*time.Hour:
		out = append(out, warn{"daily", fmt.Sprintf("The newest daily copy of the %s's file is %s old: copies may be failing (see the program's output).", who, ago(now.Sub(daily)))})
	}
	return out
}

// ------------------------------------------------------------------ the two programs

func (x *Exchange) tellSet(r TellReq) (TellView, error) {
	return x.tell.set(r, func() string {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.save()
		return x.saveErr
	})
}

func (x *Exchange) tellRound(now time.Time) {
	if x.tell.addr() == "" {
		return
	}
	ws := stuck("exchange", x.beat.Load(), now)
	if ws == nil {
		h, _ := x.healthView(empty{})
		ws = h.warns
	}
	x.tell.round(now, ws)
}

func (t *Tower) tellSet(r TellReq) (TellView, error) {
	return t.tell.set(r, func() string {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.save()
		return t.saveErr
	})
}

func (t *Tower) tellRound(now time.Time) {
	if t.tell.addr() == "" {
		return
	}
	ws := stuck("watchtower", t.beat.Load(), now)
	if ws == nil {
		ws = append(chainWarnings(t.chainHeights(), now), t.warnings(now)...)
	}
	t.tell.round(now, ws)
}

// warnings is what looks wrong at the watchtower, but for its nodes.
func (t *Tower) warnings(now time.Time) []warn {
	t.mu.Lock()
	file, saveErr, daily, dailyErr := t.file, t.saveErr, t.daily.made, t.daily.err
	poor := map[string]bool{}
	for _, tw := range t.wallets {
		for _, v := range tw.EVM {
			if v.Note != "" && !v.Done {
				poor[v.Chain] = true
			}
		}
	}
	t.mu.Unlock()
	out := computerWarnings("watchtower", folderOf(file), daily, dailyErr, saveErr, now)
	low := make([]string, 0, len(poor))
	for id := range poor {
		low = append(low, id)
	}
	sortChains(low)
	for _, id := range low {
		out = append(out, warn{"submit " + id, fmt.Sprintf("The watchtower couldn't submit a wallet's newest state on %s: see What it did lately on its page. It may need more test coins for fees.", chainName(id))})
	}
	return append(out, t.odd.warnings(now)...)
}
