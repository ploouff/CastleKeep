package exchange

import (
	"errors"
	"maps"
	"math/big"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

func (x *Exchange) LookVault(r talk.LookReq) (talk.LookResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if nodes.IsEVM(r.Chain) || r.Chain == "" {
		return x.lookEVM(r)
	}
	xc := x.Chains[r.Chain]
	if xc == nil {
		return talk.LookResp{}, basics.UserErr("Unknown chain.")
	}
	if xc.Mode == "offline" {
		return talk.LookResp{}, basics.UserErr("The exchange is offline.")
	}
	if r.VaultID == "" {
		out := talk.LookResp{Index: -1}
		for _, v := range x.Vaults {
			if v.Account == r.Account && v.Chain == r.Chain && v.Opened && len(v.States) > 0 && (v.Closed == "" && !xc.C.UnknownID(v.Gens[0].VaultOut.Hash) || v.shareWaits(xc.C)) {
				out.Vaults = append(out.Vaults, v.id)
			}
		}
		sort.Strings(out.Vaults)
		return out, nil
	}
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return talk.LookResp{}, err
	}
	if v.Account != r.Account || v.Chain != r.Chain || !v.Opened || len(v.States) == 0 {
		return talk.LookResp{}, basics.UserErr(talk.UnknownVault)
	}
	rec := rules.SaveVault(v.Def, v.Gens, v.States)
	out := talk.LookResp{Index: v.Latest().Index, PutBack: v.PutBack}
	if r.Have < 0 {
		out.Def = &rec.Def
	}
	if r.Gens >= 0 && r.Gens < len(rec.Gens) {
		out.Gens = rec.Gens[r.Gens:]
	}
	for i := max(r.Have, 0); i < len(rec.States); i++ {
		s := rec.States[i]
		if !s.Revoked {
			s.RSecret = nil // ours until a newer state replaces it
		}
		s.USecret = nil
		out.States = append(out.States, s)
	}
	if v.SpliceTx != nil && !v.spliceFinished {
		out.Splice = nodes.TxRec(v.SpliceTx)
	}
	if p := v.Pend; p != nil && p.Kind == "order" {
		out.Offer = p.St.UHash
	}
	for _, s := range v.Dropped {
		if s.Index == out.Index+1 {
			out.Given = append(out.Given, s.USecret)
		}
	}
	return out, nil
}

func (x *Exchange) lookEVM(r talk.LookReq) (talk.LookResp, error) {
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return talk.LookResp{}, err
	}
	if xe.Mode == "offline" {
		return talk.LookResp{}, basics.UserErr("The exchange is offline.")
	}
	out := talk.LookResp{Index: -1}
	if r.VaultID == "" {
		for id, v := range xe.Vaults {
			if v.Account == r.Account && !v.Closed && len(v.States) > 0 {
				out.Vaults = append(out.Vaults, id)
			}
		}
		sort.Strings(out.Vaults)
		if r.Owner != "" {
			out.New, out.More, err = xe.lookOwned(r.Owner)
		}
		return out, err
	}
	v := xe.Vaults[r.VaultID]
	if v == nil || v.Account != r.Account {
		return talk.LookResp{}, basics.UserErr(talk.UnknownVault)
	}
	out.PutBack = v.PutBack
	if v.PQ != nil {
		out.Exch = v.PQ.Book.Key()
	}
	if len(v.States) > 0 {
		out.Index = v.Latest().Index
		if from := max(r.Have, 0); from < len(v.States) {
			out.EVM = rules.WEthStateRecs(v.States[from:])
		}
	}
	if v.Pend != nil && (v.Pend.Kind == "fund" || v.Pend.Kind == "capacity") {
		out.Fund = v.fundAmt
	}
	if v.Pend != nil && v.Pend.Kind == "order" {
		out.Offer = rules.OfferMark(v.Pend.st.Index, v.Pend.st.UserSats)
	}
	return out, nil
}

// OwnedMost is how many vaults one request makes the exchange look at.
var OwnedMost = 25

// lookOwned finds a wallet's vaults with this exchange in the contracts that
// the exchange hasn't registered: their wallet stopped before it could.
func (xe *XEth) lookOwned(owner string) (keys []string, more bool, err error) {
	if xe.C.Sol != nil {
		vaults, err := xe.C.SolOwned(map[int]string{8: owner, 40: xe.Addr})
		if err != nil {
			return nil, false, basics.UserErr("The exchange couldn't read its Solana node. Try again in a moment.")
		}
		for at, v := range vaults {
			key := nodes.SolVaultID(at, v.Opened).String()
			if have := xe.Vaults[key]; v.Status != 0 || have != nil && (len(have.States) > 0 || have.Closed) {
				continue
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) > OwnedMost {
			keys, more = keys[:OwnedMost], true
		}
		return keys, more, nil
	}
	if more, err = xe.scanOwners(); err != nil {
		return nil, false, basics.UserErr("The exchange couldn't read the %s. Try again in a moment.", nodes.ContractWord(xe.ID))
	}
	for key, user := range xe.Owners {
		if v := xe.Vaults[key]; !strings.EqualFold(user, owner) || v != nil && (len(v.States) > 0 || v.Closed) {
			continue // (without a state its wallet stopped in the middle of registering it)
		}
		pq, id, _ := rules.ParseEthVault(xe.ID, key)
		cv, err := map[bool]*nodes.EthEngine{false: xe.C, true: xe.Q}[pq].At(id).ReadVaultID(id)
		if err != nil {
			return nil, false, basics.UserErr("The exchange couldn't read the %s. Try again in a moment.", nodes.ContractWord(xe.ID))
		}
		if cv.Closed {
			delete(xe.Owners, key)
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, more, nil
}

// OwnersBack is how far the exchange goes back over what it had looked at
// before it stopped: a public network can still change its last few blocks.
var OwnersBack = int64(50)

// scanOwners reads whose the vaults in the contracts are, from where it got
// to (up to OwnedMost in each at a time). The exchange also does it by itself
// now and then, and saves how far it got, so a wallet that asks doesn't wait
// for every vault anyone ever opened. more: it isn't at the end yet.
func (xe *XEth) scanOwners() (more bool, err error) {
	xe.Scanned = time.Now()
	if xe.Owners == nil {
		xe.Owners, xe.OwnersAt = map[string]string{}, map[string]int64{}
	}
	if xe.goBack {
		for k, n := range xe.OwnersAt {
			least := int64(0)
			if n >= nodes.FirstVault {
				least = nodes.FirstVault
			}
			xe.OwnersAt[k] = max(least, n-OwnersBack)
		}
		xe.goBack = false
	}
	for _, where := range []struct {
		c     *nodes.EthEngine
		pq    bool
		first int64
	}{{xe.C, false, nodes.FirstVault}, {xe.Q, true, nodes.FirstVault}, {xe.C.Older, false, 0}, {xe.Q.Older, true, 0}} {
		c, pq := where.c, where.pq
		if c == nil || c.Contract == "" {
			continue
		}
		at := strings.ToLower(c.Contract)
		if xe.OwnersAt[at] == 0 && !c.Dollars {
			xe.OwnersAt[at] = where.first
		}
		b, err := c.EthCall(nodes.Calldata("nextId()"))
		if err != nil || len(b) < 32 {
			return false, errOwners
		}
		next := new(big.Int).SetBytes(b[:32]).Int64()
		for n := 0; xe.OwnersAt[at] < next; n++ {
			if n == OwnedMost {
				more = true
				break
			}
			id := big.NewInt(xe.OwnersAt[at])
			cv, err := c.ReadVaultID(id)
			if err != nil || nodes.HexBig(cv.User).Sign() == 0 { // (a public node can be a block behind the one that knew the number)
				return false, errOwners
			}
			if strings.EqualFold(cv.Exchange, xe.Addr) && !cv.Closed {
				xe.Owners[rules.EthVaultKey(pq, id)] = cv.User
			}
			xe.OwnersAt[at]++
		}
	}
	return more, nil
}

var errOwners = errors.New("couldn't read the vaults in the contract")

// ownersSave and ownersLoad: what scanOwners found, in the exchange's file.
func (xe *XEth) ownersSave() (owners map[string]string, at map[string]int64) {
	for key, user := range xe.Owners {
		if v := xe.Vaults[key]; v == nil || len(v.States) == 0 && !v.Closed {
			if owners == nil {
				owners = map[string]string{}
			}
			owners[key] = user
		}
	}
	return owners, maps.Clone(xe.OwnersAt)
}

func (xe *XEth) ownersLoad(owners map[string]string, at map[string]int64) {
	if len(at) == 0 {
		return
	}
	xe.Owners, xe.OwnersAt = map[string]string{}, map[string]int64{}
	for k, v := range owners {
		xe.Owners[k] = v
	}
	for k, n := range at {
		xe.OwnersAt[k] = n
	}
	xe.goBack = true
}

// shareWaits: the user closed this vault by publishing a state, and nobody has
// collected their delayed share of it yet. A copy from before the vault was
// opened has to hear of it to do that.
func (v *XVault) shareWaits(c *nodes.ChainConn) bool {
	s := v.Published
	return v.Closed == "published" && v.PublishedBy == "user" && s != nil && s.UIdx >= 0 && v.SweepKind == "" && !c.Spent(s.UOut())
}
