package basics

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// LastOf is the end of a list: a page that asks every few seconds needn't get
// all of it.
func LastOf[T any](list []T, n int) []T { return list[max(0, len(list)-n):] }

// CarryOn runs one regular look (f). If the program trips over something in
// it, that look ends there, it's printed once, and the next one comes as
// usual: a mistake at one vault mustn't stop the program that guards them all.
func CarryOn(what string, f func()) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if _, ours := p.(runtime.Error); !ours {
			panic(p)
		}
		Tripped.Lock()
		defer Tripped.Unlock()
		if text := fmt.Sprint(p); Tripped.Last[what] != text {
			Tripped.Last[what] = text
			fmt.Printf("A mistake in the program (%s): %v. It carries on.\n%s\n", what, p, debug.Stack())
		}
	}()
	f()
}

var Tripped = struct {
	sync.Mutex
	Last map[string]string
}{Last: map[string]string{}}

// Warn is something the operator should look at.
type Warn struct {
	Key  string // the same while it lasts, whatever its numbers do
	Text string // for the page
}

func WarnTexts(ws []Warn) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Text)
	}
	return out
}

// TellText is a warning as it's sent: without what comes after the first ": "
// or a bracket, which may name a file, an address or a node.
func (w Warn) TellText() string {
	s, _, cut := strings.Cut(w.Text, ": ")
	if i := strings.Index(s, " ("); i > 0 {
		s, cut = s[:i], true
	}
	if s = strings.TrimSpace(s); cut && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// AllAtOnce asks a few nodes several things at the same time, before a
// program takes its lock, so what it does next finds the answers in the cache
// and a slow node doesn't hold up everyone else.
func AllAtOnce(reads []func()) {
	var wg sync.WaitGroup
	room := make(chan struct{}, 8)
	for _, read := range reads {
		wg.Add(1)
		go func(read func()) {
			defer wg.Done()
			room <- struct{}{}
			read()
			<-room
		}(read)
	}
	wg.Wait()
}

func Today() string { return time.Now().UTC().Format("2006-01-02") }
