package exchange

// Shared mode: the exchange, the chains program and the watchtower on a server
// that other people's wallets reach over the internet (see SERVER.md).
//
//   - Every request a wallet sends the exchange carries its account, its
//     account key, the time and a signature (SignedHeaders). On a shared
//     exchange (-shared) the exchange checks the signature, keeps the first key
//     each account used, refuses a request it has already seen, and checks that
//     the account or vault in the request belongs to the signer (authorize).
//   - Changing the exchange's modes and prices, the admin page's data and
//     /v1/tick need the operator's admin token (adminOK).
//   - On the EVM chains a wallet proves a vault is its own before the exchange
//     registers it (ClaimDigest, nodes/evm_client.go), so nobody else can take the vault's number.
//   - The chains program passes on to the Bitcoin node only the calls the
//     programs need (RPCGateway), and its faucet, mine and contract endpoints
//     only answer programs on the same computer (LocalOnly).
//   - Limits on how often and how much (door/limits.go): requests a second
//     per address and per account, accounts, vaults, orders, test cash, what
//     the watchtower keeps, calls to the node at once.
//
// Without -shared everything works as before (one computer, no checks).
// Test networks only. Not audited.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// ------------------------------------------------------------------ the exchange

// Shared makes the exchange check every request (see the top of this file).
// The admin token is kept in the exchange's file; a new one is made if there
// is none. Call it after Load.
func (x *Exchange) Shared() string {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.IsShared = true
	if x.guard == nil {
		x.guard = door.NewGuard(door.DefaultLimits())
	}
	if x.AdminToken == "" {
		x.AdminToken = basics.NewToken()
		x.Save()
	}
	return x.AdminToken
}

// authed wraps an exchange endpoint: on a shared exchange the request must be
// signed, and may only touch the signer's own account and vaults.
func authed[Req, Resp any](x *Exchange, fn func(Req) (Resp, error)) http.HandlerFunc {
	return authedH[Req](x, door.Handle(fn))
}

// authedH is authed for a handler that needs the request itself (the
// starter coins' per-connection limit, exchange/starter.go).
func authedH[Req any](x *Exchange, inner http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !x.IsShared {
			x.noteActive(peekAccount(r)) // the admin page's stats (exchange/health.go)
			inner.ServeHTTP(w, r)
			return
		}
		most := int64(1 << 20)
		if g := x.limits(); g != nil && g.Body > 0 {
			most = g.Body
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, most+1))
		if err != nil {
			door.WriteErr(w, http.StatusBadRequest, "Bad request.")
			return
		}
		if int64(len(body)) > most {
			door.WriteErr(w, http.StatusRequestEntityTooLarge, "That request is too big.")
			return
		}
		acct, err := x.checkSigned(r, body)
		if err == nil {
			// (Nothing goes on that authorize hasn't seen: a request that can't
			// be read ends here, whatever handle would make of it.)
			var req Req
			if err := json.Unmarshal(body, &req); err != nil {
				door.WriteErr(w, http.StatusBadRequest, "Bad request: "+err.Error())
				return
			}
			err = x.Authorize(acct, req)
		}
		if err != nil {
			code := http.StatusForbidden
			if basics.IsLimit(err) {
				code = http.StatusTooManyRequests
			}
			door.NoteOdd(w, err) // door/odd.go
			door.WriteErr(w, code, err.Error())
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		x.noteActive(acct)
		inner.ServeHTTP(w, r)
	}
}

// checkSigned checks a request's signature and returns its account. The
// first key an account signs with is kept: later requests must use it.
func (x *Exchange) checkSigned(r *http.Request, body []byte) (string, error) {
	acct, keyHex, ts, sigHex := r.Header.Get(door.HdrAccount), r.Header.Get(door.HdrKey), r.Header.Get(door.HdrTime), r.Header.Get(door.HdrSig)
	nonce := r.Header.Get(door.HdrNonce)
	if acct == "" || sigHex == "" {
		return "", door.Odd(door.OddSignature, "", basics.UserErr("This exchange is shared, so your wallet must sign every request. Update your wallet program."))
	}
	if !door.ValidAccount(acct) {
		return "", basics.UserErr("Bad account name.")
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	now := time.Now().Unix()
	if err != nil || t < now-door.RequestWindow || t > now+door.RequestWindow {
		return "", door.Odd(door.OddTime, acct, basics.UserErr("Your request's time is more than 5 minutes off the exchange's. Check your computer's clock."))
	}
	kb, err1 := hex.DecodeString(keyHex)
	sb, err2 := hex.DecodeString(sigHex)
	if err1 != nil || err2 != nil {
		return "", door.Odd(door.OddSignature, acct, basics.UserErr("Your request's signature can't be read."))
	}
	if len(nonce) > 64 || !rules.KeySigned(kb, door.RequestDigest(r.URL.Path, ts, nonce, body), sb) {
		return "", door.Odd(door.OddSignature, acct, basics.UserErr("Your request's signature doesn't check out."))
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if known, ok := x.AcctKeys[acct]; ok && known != keyHex {
		return "", door.Odd(door.OddOther, acct, basics.UserErr("That account belongs to another wallet (a different key)."))
	}
	if _, dup := x.seen[sigHex]; dup {
		return "", door.Odd(door.OddTwice, acct, basics.UserErr("This request was already used once."))
	}
	if len(x.seen) > 1000 {
		for k, at := range x.seen {
			if at < now-2*door.RequestWindow {
				delete(x.seen, k)
			}
		}
	}
	x.seen[sigHex] = now
	if x.guard != nil && !x.guard.Acct.Allow(acct) {
		return "", door.Odd(door.OddMany, acct, basics.LimitErr(basics.TooManyWallet))
	}
	if _, ok := x.AcctKeys[acct]; !ok {
		if x.guard != nil {
			if err := x.guard.NewAddress(door.AddrOf(r), len(x.AcctKeys), "account"); err != nil {
				return "", err
			}
		}
		x.AcctKeys[acct] = keyHex
		x.Save()
	}
	return acct, nil
}

// Authorize checks that a signed request only touches the signer's own
// account and vaults. Every request type the exchange takes is listed: one
// that isn't is refused.
func (x *Exchange) Authorize(acct string, req any) error {
	if r, ok := req.(talk.PageReq); ok {
		if r.Account != acct {
			return door.Odd(door.OddOther, acct, basics.UserErr("That account isn't yours."))
		}
		return x.mayRead(acct, r) // each of them comes back here
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	mine := func(a string) error {
		if a != acct {
			return door.Odd(door.OddOther, acct, basics.UserErr("That account isn't yours."))
		}
		return nil
	}
	vault := func(id string) error {
		if v := x.Vaults[id]; v != nil {
			return mine(v.Account)
		}
		return nil // an unknown vault is the endpoint's to report
	}
	leg := func(chain, id string) error {
		if v := x.find(chain, id); v != nil {
			return mine(v.base().Account)
		}
		return nil
	}
	evault := func(chain, id string) error { return leg(nodes.EVMID(chain), id) }
	both := func(a, b error) error {
		if a != nil {
			return a
		}
		return b
	}
	switch r := req.(type) {
	case talk.OpenKeysReq:
		return mine(r.Account)
	case talk.OpenStartReq:
		return vault(r.VaultID)
	case talk.OpenFinishReq:
		return vault(r.VaultID)
	case talk.OrderReq:
		return vault(r.VaultID)
	case talk.CommitReq:
		return vault(r.VaultID)
	case talk.DropReq:
		return leg(r.Chain, r.VaultID)
	case talk.SettleReq:
		return vault(r.VaultID)
	case talk.LookReq:
		if r.VaultID == "" {
			return mine(r.Account)
		}
		return both(mine(r.Account), leg(r.Chain, r.VaultID))
	case talk.ShowReq:
		return both(mine(r.Account), leg(r.Chain, r.VaultID))
	case talk.CapacityReq:
		return vault(r.VaultID)
	case talk.CapacityCommitReq:
		return vault(r.VaultID)
	case talk.CapacityFinishReq:
		return vault(r.VaultID)
	case talk.CashReq:
		return mine(r.Account)
	case talk.EthChainReq, talk.InfoReq:
		return nil // prices and addresses, the same for everyone
	case talk.EthOpenReq:
		return both(mine(r.Account), evault(r.Chain, r.VaultID))
	case talk.EthOrderReq:
		return evault(r.Chain, r.VaultID)
	case talk.EthCommitReq:
		return evault(r.Chain, r.VaultID)
	case talk.EthCapacityReq:
		return evault(r.Chain, r.VaultID)
	case talk.EthSettleReq:
		return evault(r.Chain, r.VaultID)
	case talk.EthBookReq:
		return mine(r.Account)
	case talk.EthPagesReq:
		return both(mine(r.Account), evault(r.Chain, r.VaultID))
	case talk.SwapReq:
		return both(mine(r.Account), both(leg(r.From.Chain, r.From.VaultID), leg(r.To.Chain, r.To.VaultID)))
	case talk.SwapBuyReq:
		return both(mine(r.Account), leg(r.Chain, r.VaultID))
	case talk.PlaceReq:
		if r.Pay != "" {
			usd, vault := nodes.PayVault(r.Pay)
			return both(both(mine(r.Account), leg(usd, vault)), leg(r.Chain, r.VaultID))
		}
		return both(mine(r.Account), leg(r.Chain, r.VaultID))
	case talk.CancelReq:
		return mine(r.Account)
	case talk.BookReq:
		if r.Account == "" {
			return nil
		}
		return mine(r.Account)
	case talk.FillReq:
		return mine(r.Account)
	case talk.StarterInfoReq:
		return mine(r.Account)
	case rules.ReservesProofReq:
		return mine(r.Account)
	case talk.StarterReq:
		return mine(r.Account)
	case talk.FirstInfoReq:
		return nil
	case talk.FirstReq:
		return mine(r.Account)
	}
	return basics.UserErr("That request isn't allowed on a shared exchange.")
}

// adminOK: off a shared exchange anyone on this computer is the operator; on
// one, the request must carry the admin token.
func (x *Exchange) adminOK(r *http.Request) bool {
	x.Mu.Lock()
	shared, tok := x.IsShared, x.AdminToken
	x.Mu.Unlock()
	return !shared || door.IsAdmin(r, tok)
}
