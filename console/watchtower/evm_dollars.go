package watchtower

import (
	"castlekeep-console/nodes"
)

// attachUSD lets the watchtower submit the states of dollar vaults too, with
// the same fee key (t.mu held).
func (t *Tower) attachUSD(eth *TowerEVM, ep nodes.EthEndpoint) {
	id := nodes.USDOn(eth.ID)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	t.EVM[id] = &TowerEVM{ID: id, ticker: eth.ticker, C: nodes.USDLight(eth.C, ep.USDContract), Public: ep.Public}
}
