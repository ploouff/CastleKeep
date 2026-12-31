package basics

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const Unit = 100_000_000 // base units per coin

type Event struct {
	ID     int    `json:"id"`
	Height int64  `json:"height"`
	Time   string `json:"time"`
	Kind   string `json:"kind"` // info, ok, bad, warn, sign
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Txid   string `json:"txid,omitempty"`
}

var ErrUser = errors.New("")

func UserErr(f string, a ...any) error { return fmt.Errorf("%w%s", ErrUser, fmt.Sprintf(f, a...)) }

func FmtCoin(s int64, ticker string) string {
	neg := s < 0
	if neg {
		s = -s
	}
	if ticker == "USD" { // dollars in a vault (wallet/dollars.go): $1,234.56
		return strings.Repeat("-", map[bool]int{true: 1}[neg]) + FmtCash(s/USDCent)
	}
	str := fmt.Sprintf("%d.%08d", s/Unit, s%Unit)
	str = strings.TrimRight(strings.TrimRight(str, "0"), ".")
	if neg {
		str = "-" + str
	}
	return str + " " + ticker
}

func FmtUSD(cents int64) string {
	d := cents / 100
	s := fmt.Sprintf("%d", d)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return "$" + string(out)
}

// EventLog is embedded by engines.
type EventLog struct {
	logMu  sync.Mutex // two tabs can do things at once
	Events []Event
	last   int // the newest event's number: they keep counting when old ones are dropped
}

// eventsKeep is how many events a page shows at most.
const eventsKeep = 300

func (l *EventLog) Add(height int64, kind, title, detail, txid string) {
	l.logMu.Lock()
	defer l.logMu.Unlock()
	l.last++
	l.Events = append(l.Events, Event{
		ID: l.last, Height: height, Time: time.Now().Format("15:04:05"),
		Kind: kind, Title: title, Detail: detail, Txid: txid,
	})
	if n := len(l.Events) - eventsKeep; n > 0 {
		l.Events = append([]Event(nil), l.Events[n:]...)
	}
}

// Shown is the events for a snapshot.
func (l *EventLog) Shown() []Event {
	l.logMu.Lock()
	defer l.logMu.Unlock()
	return append([]Event(nil), l.Events...)
}

func DescribeHours(minutes float64) string {
	if minutes < 60 {
		return fmt.Sprintf("about %.0f minutes", minutes)
	}
	h := minutes / 60
	if h < 48 {
		return fmt.Sprintf("about %.0f hours", h)
	}
	return fmt.Sprintf("about %.0f days", h/24)
}
