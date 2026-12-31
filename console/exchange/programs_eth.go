package exchange

import (
	"sort"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// ethAdminView adds the EVM chains to the admin page's data (x.mu held).
func (x *Exchange) ethAdminView(out *XStateResp) {
	for _, xe := range x.EVM {
		x.evmAdminView(xe, out)
	}
	sort.Slice(out.Vaults, func(i, j int) bool { return out.Vaults[i].ID < out.Vaults[j].ID })
}

func (x *Exchange) evmAdminView(xe *XEth, out *XStateResp) {
	cv := XChainView{ID: xe.ID, Ticker: xe.Ticker, Mode: xe.Mode, Price: xe.Price, Wallet: xe.C.Coins(xe.Addr),
		Name: nodes.EVMName(xe.ID), Color: nodes.EVMColor(xe.ID), Badge: nodes.EVMBadge(xe.ID), Note: xe.SetupNote}
	if xe.C.Public {
		c, _ := nodes.EVMByID(xe.ID)
		cv.Name, cv.Address, cv.Explorer, cv.Faucet = c.NetName(), xe.Addr, c.Explorer, nodes.FaucetFor[xe.ID]
	}
	out.Chains = append(out.Chains, cv)
	for id, v := range xe.Vaults {
		if len(v.States) == 0 {
			continue
		}
		st := "open"
		if v.Closed {
			st = "closed"
		} else if v.Exiting {
			st = "exiting"
		} else if v.Settling {
			st = "settling"
		}
		l := v.Latest()
		out.Vaults = append(out.Vaults, XVaultView{xe.ID + "-" + nodes.VaultLabel(xe.ID, id), v.Account, xe.ID, st, l.UserSats, l.ExchSats, len(v.States), basics.LastOf(v.Events, 3)})
	}
}
