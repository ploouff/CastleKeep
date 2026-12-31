package exchange

import (
	"time"

	"castlekeep-console/health"
	"castlekeep-console/talk"
)

func (x *Exchange) tellSet(r health.TellReq) (health.TellView, error) {
	return x.Tell.Set(r, func() string {
		x.Mu.Lock()
		defer x.Mu.Unlock()
		x.Save()
		return x.SaveErr
	})
}

func (x *Exchange) TellRound(now time.Time) {
	if x.Tell.Addr() == "" {
		return
	}
	ws := health.Stuck("exchange", x.Beat.Load(), now)
	if ws == nil {
		h, _ := x.healthView(talk.Empty{})
		ws = h.warns
	}
	x.Tell.Round(now, ws)
}
