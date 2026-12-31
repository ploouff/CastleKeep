package watchtower

import (
	"castlekeep-console/basics"
	"castlekeep-console/health"
	"castlekeep-console/nodes"
)

func (t *Tower) chainHeights() []health.XChainHealth {
	var asks []nodes.HeightAsk
	t.Mu.Lock()
	for id, tc := range t.Chains {
		if tc.C != nil && tc.C.RPC != nil {
			asks = append(asks, tc.C.HeightAsk(id, tc.cfg))
		}
	}
	for id, te := range t.EVM {
		if te.C != nil && !basics.IsUSD(id) {
			asks = append(asks, te.C.HeightAsk(id))
		}
	}
	t.Mu.Unlock()
	return t.heights.Ask(asks)
}
