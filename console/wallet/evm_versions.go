package wallet

import (
	"strings"

	"castlekeep-console/nodes"
)

// isContract: addr is one of the vault contracts here.
func (we *WEth) isContract(addr string) bool {
	for _, e := range []*nodes.EthEngine{we.C, we.Q} {
		if e != nil && (e.Contract != "" && strings.EqualFold(addr, e.Contract) || nodes.OlderOf(e) != "" && strings.EqualFold(addr, nodes.OlderOf(e))) {
			return true
		}
	}
	return false
}
