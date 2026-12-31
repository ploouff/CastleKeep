package health

import (
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// XChainHealth is one chain's newest block, as far as the exchange can tell.
type XChainHealth struct {
	Chain  string
	Height int64  `json:",omitempty"`
	Since  int64  `json:",omitempty"` // when the exchange first saw that height (Unix seconds); 0 = before it looked
	Looked int64  `json:",omitempty"` // with no Since: when it first looked (the height hasn't changed after that)
	Err    string `json:",omitempty"`
	Public bool   `json:",omitempty"` // a public test network: new blocks come by themselves
}

// HeightBook is when each chain's newest block was first seen.
type HeightBook struct {
	mu   sync.Mutex
	seen map[string]seenHeight
}

// seenHeight is a chain's newest block as this program saw it last.
type seenHeight struct {
	n     int64
	at    int64 // when it was first seen
	first bool  // it was already there at the first look, so it's older than at
}

// FolderOf is the folder a program's file is in, written out.
func FolderOf(file string) string {
	if file == "" {
		return "."
	}
	dir, _ := filepath.Abs(filepath.Dir(file))
	return dir
}

// Ask asks each node for its newest block, all at once and at most 10 seconds
// each. No program's lock is held: a public node may be slow.
func (h *HeightBook) Ask(asks []nodes.HeightAsk) []XChainHealth {
	out := make([]XChainHealth, len(asks))
	var wg sync.WaitGroup
	for i, a := range asks {
		wg.Add(1)
		go func(i int, a nodes.HeightAsk) {
			defer wg.Done()
			got := make(chan XChainHealth, 1)
			go func() {
				n, err := a.Get()
				r := XChainHealth{Chain: a.ID, Height: n, Public: a.Public}
				if err != nil {
					r.Err = err.Error()
				}
				got <- r
			}()
			select {
			case r := <-got:
				out[i] = r
			case <-time.After(10 * time.Second):
				out[i] = XChainHealth{Chain: a.ID, Public: a.Public, Err: "no answer in 10 seconds"}
			}
		}(i, a)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return nodes.ChainOrder(out[i].Chain) < nodes.ChainOrder(out[j].Chain) })
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]seenHeight{}
	}
	now := time.Now().Unix()
	for i, c := range out {
		if c.Err != "" {
			continue
		}
		seen, ok := h.seen[c.Chain]
		if !ok || seen.n != c.Height {
			seen = seenHeight{c.Height, now, !ok}
			h.seen[c.Chain] = seen
		}
		if seen.first {
			out[i].Looked = seen.at
		} else {
			out[i].Since = seen.at
		}
	}
	return out
}

// ChainWarnings: a node that doesn't answer, or a public network with no new
// block for a while (private test chains only get blocks when someone mines).
func ChainWarnings(cs []XChainHealth, now time.Time) []basics.Warn {
	var out []basics.Warn
	for _, c := range cs {
		switch {
		case c.Err != "":
			out = append(out, basics.Warn{Key: "node " + c.Chain, Text: fmt.Sprintf("Can't reach the %s node: %s.", nodes.ChainName(c.Chain), c.Err)})
		case c.Public && c.Since+c.Looked != 0: // only one of them is set
			quiet := now.Sub(time.Unix(c.Since+c.Looked, 0))
			if (c.Chain == "btc" && quiet > time.Hour) || (c.Chain != "btc" && quiet > 15*time.Minute) {
				out = append(out, basics.Warn{Key: "blocks " + c.Chain, Text: fmt.Sprintf("No new %s block for %s: is the node still in touch with the network?", nodes.ChainName(c.Chain), basics.Ago(quiet))})
			}
		}
	}
	return out
}
