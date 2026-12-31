package main

// The rules: the one place that decides whether something is safe to sign or
// to take from the other side. The wallet, the exchange and the watchtower all
// ask here, on every network:
//
//   - rules.go: how a trade changes who owns what, and what an order allows
//   - rules_btc.go: Bitcoin and Litecoin vaults
//   - rules_evm.go: vaults in a contract (Ethereum's kind, and Solana)
//   - rules_tower.go: what a watchtower takes from a wallet, and a wallet from it
//
// No other file checks a signature or a secret of a vault. TestRulesOnly
// (rules_test.go) fails if one starts to, so to change what's safe, change it
// here and it holds everywhere.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// party is one of a vault's two sides.
type party int

const (
	theUser party = iota
	theExchange
)

// ------------------------------------------------------------------ who owns what

// split is what a state of a vault says: who owns how much of it.
type split struct {
	Index      int // the state's number
	User, Exch int64
}

func (s split) total() int64 { return s.User + s.Exch }

// after is the split that follows once the user sold or bought ("buy") sats.
func (s split) after(side string, sats int64) split {
	if side == "buy" {
		sats = -sats
	}
	return split{s.Index + 1, s.User - sats, s.Exch + sats}
}

// giving is the split that follows if the user's side of it is user.
func (s split) giving(user int64) split { return split{s.Index + 1, user, s.total() - user} }

// grown is the split that follows once the exchange added sats of its own, for
// a fee out of the user's share.
func (s split) grown(sats, fee int64) split {
	return split{s.Index + 1, s.User - fee, s.Exch + sats + fee}
}

// short says whose coins aren't enough for this split, if anyone's.
func (s split) short() bool { return s.User < 0 || s.Exch < 0 }

// agreed: a split the exchange offers has to be exactly the one the wallet
// worked out itself, with nothing gone missing.
func (s split) agreed(want split) error {
	if s != want || want.short() || want.Index < 0 {
		return userErr("The exchange offered a different split than agreed. Refusing.")
	}
	return nil
}

// ------------------------------------------------------------------ prices

// worsePrice turns down an offer at price if that's worse than worst (0: any
// will do). step: it's the trade of a one-step buy (wallet_buy.go).
func worsePrice(side string, price, worst int64, step bool) error {
	switch {
	case !worseThan(side, price, worst):
		return nil
	case step:
		return overPrice{price, worst}
	}
	return userErr("The price is %s now, and this was for %s or better. Nothing happened: look at the new price and try again.", fmtPrice(price), fmtPrice(worst))
}

func worseThan(side string, price, worst int64) bool {
	return worst > 0 && !(side == "buy" && price <= worst || side == "sell" && price >= worst)
}

// orderTerms are what the user asked for with a limit order, and what's left
// of it. A fill has to fit them.
type orderTerms struct {
	Side  string
	Price int64
	Left  int64 // not filled yet
	Rest  int64 // of that, what never fills any more: the order ended
	Ended int64 // when it did (Unix seconds); 0: it didn't
	Fee   int64 // the rate it was placed with (exchange_fee.go)
	Over  int64 // what its fills took beyond the exact sum, in parts of a cent
}

// endedSign is how long the wallet still signs fills of an order that's over.
// One can have matched just before, and the other side signs first sometimes
// (fillWaitMost). Any later, and the exchange could pick a fill that suits it.
const endedSign = time.Hour

// mayFill: the wallet still signs a fill of this many sats.
func (o orderTerms) mayFill(sats int64, now time.Time) bool {
	return sats > 0 && sats <= o.Left-o.Rest && (o.Ended == 0 || now.Unix()-o.Ended <= int64(endedSign/time.Second))
}

// fits: a fill is on the order's side, for no more than is left of it and at
// its price or better. (Dollars and cents: agrees.)
func (o orderTerms) fits(f FillOffer, now time.Time) bool {
	return o.Side == f.Side && f.Price > 0 && o.mayFill(f.Sats, now) && !worseThan(o.Side, f.Price, o.Price)
}

// skimMost is how far an order's fills together may be from the exact sum,
// against the wallet. Signed out of order they can be a few cents off for a
// while; an exchange that takes a cent too many each time is stopped here.
const skimMost = 10 * centParts

// agrees checks what the exchange says a fill of this order moves: each sum may
// only be rounded to a cent next to it. over is what the order's fills then
// took beyond the exact sum, in parts of a cent.
func (o orderTerms) agrees(f FillOffer) (cost, fee, over int64, ok bool) {
	exact, r := divRest(f.Sats, f.Price, centParts)
	if !f.Priced { // an exchange from before, or a fill from then
		return exact, mulDiv64(exact, o.Fee, 10_000), o.Over, true
	}
	exactFee, fr := divRest(f.Cost, o.Fee, 10_000)
	c, d := f.Cost-exact, f.Fee-exactFee
	if c < 0 || c > 1 || d < 0 || d > 1 {
		return f.Cost, f.Fee, o.Over, false
	}
	over = c*centParts - r
	if o.Side == "sell" {
		over = -over
	}
	over += o.Over + (d*10_000-fr)*(centParts/10_000)
	return f.Cost, f.Fee, over, over <= skimMost
}

// ------------------------------------------------------------------ signatures with an account's key

// keySigned: sig is a valid signature on digest with this public key (32
// bytes). Accounts, usernames' cards and requests are signed this way.
func keySigned(pub, digest, sig []byte) bool {
	pk, err := schnorr.ParsePubKey(pub)
	if err != nil {
		return false
	}
	s, err := schnorr.ParseSignature(sig)
	return err == nil && s.Verify(digest, pk)
}

// didAsk: the exchange can show that this wallet asked for the buying
// capacity it added, which this copy of the wallet doesn't remember. Without
// that, anyone who runs an exchange could put coins into a vault and take the
// fee for it.
func didAsk(acct *btcec.PrivateKey, digest, ask []byte) bool {
	return keySigned(xonly(acct), digest, ask)
}

// ------------------------------------------------------------------ cards: where a username's friends send coins

const cardMost = 32 // addresses on a card

// cardDigest is what a card's signature is over.
func cardDigest(c *PayCard) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "castlekeep-pay-card-1\n%s\n%s\n%d\n", strings.ToLower(c.User), c.Key, c.At)
	ids := make([]string, 0, len(c.Addrs))
	for id := range c.Addrs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(&b, "%s=%s\n", id, c.Addrs[id])
	}
	h := sha256.Sum256([]byte(b.String()))
	return h[:]
}

func signCard(c *PayCard, k *btcec.PrivateKey) error {
	c.Key = hex.EncodeToString(xonly(k))
	sig, err := schnorr.Sign(k, cardDigest(c))
	if err != nil {
		return err
	}
	c.Sig = hex.EncodeToString(sig.Serialize())
	return nil
}

// checkCard: the card is for this username, and signed with the key it names.
func checkCard(c *PayCard, user string) error {
	bad := userErr("That isn't a signed card for %s.", user)
	key, err := acctUser(user)
	if err != nil {
		return err
	}
	if of, err := acctUser(c.User); err != nil || of != key || len(c.Addrs) == 0 || len(c.Addrs) > cardMost {
		return bad
	}
	for id, a := range c.Addrs {
		if !cardWord(id, 16) || !cardWord(a, 100) {
			return bad
		}
	}
	kb, err1 := hex.DecodeString(c.Key)
	sb, err2 := hex.DecodeString(c.Sig)
	if err1 != nil || err2 != nil || c.Key != strings.ToLower(c.Key) {
		return bad
	}
	if !keySigned(kb, cardDigest(c), sb) {
		return bad
	}
	return nil
}

// cardWord: letters and digits only, so a line of the digest can't hold two.
func cardWord(s string, most int) bool {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) && !isDigit(s[i]) {
			return false
		}
	}
	return s != "" && len(s) <= most
}
