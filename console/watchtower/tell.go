package watchtower

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/health"
	"castlekeep-console/nodes"
)

func (t *Tower) tellSet(r health.TellReq) (health.TellView, error) {
	return t.Tell.Set(r, func() string {
		t.Mu.Lock()
		defer t.Mu.Unlock()
		t.Save()
		return t.SaveErr
	})
}

func (t *Tower) TellRound(now time.Time) {
	if t.Tell.Addr() == "" {
		return
	}
	ws := health.Stuck("watchtower", t.beat.Load(), now)
	if ws == nil {
		ws = append(health.ChainWarnings(t.chainHeights(), now), t.warnings(now)...)
	}
	t.Tell.Round(now, ws)
}

// warnings is what looks wrong at the watchtower, but for its nodes.
func (t *Tower) warnings(now time.Time) []basics.Warn {
	t.Mu.Lock()
	file, saveErr, daily, dailyErr := t.file, t.SaveErr, t.Daily.Made, t.Daily.Err
	poor := map[string]bool{}
	for _, tw := range t.Wallets {
		for _, v := range tw.EVM {
			if v.Note != "" && !v.Done {
				poor[v.Chain] = true
			}
		}
	}
	t.Mu.Unlock()
	out := health.ComputerWarnings("watchtower", health.FolderOf(file), daily, dailyErr, saveErr, now)
	low := make([]string, 0, len(poor))
	for id := range poor {
		low = append(low, id)
	}
	nodes.SortChains(low)
	for _, id := range low {
		out = append(out, basics.Warn{Key: "submit " + id, Text: fmt.Sprintf("The watchtower couldn't submit a wallet's newest state on %s: see What it did lately on its page. It may need more test coins for fees.", nodes.ChainName(id))})
	}
	return append(out, t.Odd.Warnings(now)...)
}
