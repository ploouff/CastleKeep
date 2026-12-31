package rules

// The rules: the one place that decides whether something is safe to sign or
// to take from the other side. The wallet, the exchange and the watchtower all
// ask here, on every network:
//
//   - rules/rules.go: how a trade changes who owns what, and what an order allows
//   - rules/btc.go: Bitcoin and Litecoin vaults
//   - rules/evm.go: vaults in a contract (Ethereum's kind, and Solana)
//   - rules/tower.go: what a watchtower takes from a wallet, and a wallet from it
//
// No other file checks a signature or a secret of a vault, or builds one.
// TestMap and TestRulesOnly (walls_test.go) fail if one starts to, so to change
// what's safe, change it here and it holds everywhere.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// party is one of a vault's two sides.
type party int

const (
	TheUser party = iota
	TheExchange
)

// ------------------------------------------------------------------ who owns what

// Split is what a state of a vault says: who owns how much of it.
type Split struct {
	Index      int // the state's number
	User, Exch int64
}

func (s Split) total() int64 { return s.User + s.Exch }

// After is the split that follows once the user sold or bought ("buy") sats.
func (s Split) After(side string, sats int64) Split {
	if side == "buy" {
		sats = -sats
	}
	return Split{s.Index + 1, s.User - sats, s.Exch + sats}
}

// Giving is the split that follows if the user's side of it is user.
func (s Split) Giving(user int64) Split { return Split{s.Index + 1, user, s.total() - user} }

// Grown is the split that follows once the exchange added sats of its own, for
// a fee out of the user's share.
func (s Split) Grown(sats, fee int64) Split {
	return Split{s.Index + 1, s.User - fee, s.Exch + sats + fee}
}

// Short says whose coins aren't enough for this split, if anyone's.
func (s Split) Short() bool { return s.User < 0 || s.Exch < 0 }

// Agreed: a split the exchange offers has to be exactly the one the wallet
// worked out itself, with nothing gone missing.
func (s Split) Agreed(want Split) error {
	if s != want || want.Short() || want.Index < 0 {
		return basics.UserErr("The exchange offered a different split than agreed. Refusing.")
	}
	return nil
}

// ------------------------------------------------------------------ prices

// WorsePrice turns down an offer at price if that's worse than worst (0: any
// will do). step: it's the trade of a one-step buy (wallet/buy.go).
func WorsePrice(side string, price, worst int64, step bool) error {
	switch {
	case !worseThan(side, price, worst):
		return nil
	case step:
		return basics.OverPrice{Price: price, Most: worst}
	}
	return basics.UserErr("The price is %s now, and this was for %s or better. Nothing happened: look at the new price and try again.", basics.FmtPrice(price), basics.FmtPrice(worst))
}

func worseThan(side string, price, worst int64) bool {
	return worst > 0 && !(side == "buy" && price <= worst || side == "sell" && price >= worst)
}

// OrderTerms are what the user asked for with a limit order, and what's left
// of it. A fill has to fit them.
type OrderTerms struct {
	Side  string
	Price int64
	Left  int64 // not filled yet
	Rest  int64 // of that, what never fills any more: the order ended
	Ended int64 // when it did (Unix seconds); 0: it didn't
	Fee   int64 // the rate it was placed with (exchange/fee.go)
	Over  int64 // what its fills took beyond the exact sum, in parts of a cent
}

// endedSign is how long the wallet still signs fills of an order that's over.
// One can have matched just before, and the other side signs first sometimes
// (FillWaitMost). Any later, and the exchange could pick a fill that suits it.
const endedSign = time.Hour

// MayFill: the wallet still signs a fill of this many sats.
func (o OrderTerms) MayFill(sats int64, now time.Time) bool {
	return sats > 0 && sats <= o.Left-o.Rest && (o.Ended == 0 || now.Unix()-o.Ended <= int64(endedSign/time.Second))
}

// Fits: a fill is on the order's side, for no more than is left of it and at
// its price or better. (Dollars and cents: agrees.)
func (o OrderTerms) Fits(f talk.FillOffer, now time.Time) bool {
	return o.Side == f.Side && f.Price > 0 && o.MayFill(f.Sats, now) && !worseThan(o.Side, f.Price, o.Price)
}

// skimMost is how far an order's fills together may be from the exact sum,
// against the wallet. Signed out of order they can be a few cents off for a
// while; an exchange that takes a cent too many each time is stopped here.
const skimMost = 10 * basics.CentParts

// Agrees checks what the exchange says a fill of this order moves: each sum may
// only be rounded to a cent next to it. over is what the order's fills then
// took beyond the exact sum, in parts of a cent.
func (o OrderTerms) Agrees(f talk.FillOffer) (cost, fee, over int64, ok bool) {
	exact, r := basics.DivRest(f.Sats, f.Price, basics.CentParts)
	if !f.Priced { // an exchange from before, or a fill from then
		return exact, basics.MulDiv64(exact, o.Fee, 10_000), o.Over, true
	}
	exactFee, fr := basics.DivRest(f.Cost, o.Fee, 10_000)
	c, d := f.Cost-exact, f.Fee-exactFee
	if c < 0 || c > 1 || d < 0 || d > 1 {
		return f.Cost, f.Fee, o.Over, false
	}
	over = c*basics.CentParts - r
	if o.Side == "sell" {
		over = -over
	}
	over += o.Over + (d*10_000-fr)*(basics.CentParts/10_000)
	return f.Cost, f.Fee, over, over <= skimMost
}

// ------------------------------------------------------------------ signatures with an account's key

// KeySigned: sig is a valid signature on digest with this public key (32
// bytes). Accounts, usernames' cards and requests are signed this way
// (basics.KeySign).
func KeySigned(pub, digest, sig []byte) bool {
	pk, err := schnorr.ParsePubKey(pub)
	if err != nil {
		return false
	}
	s, err := schnorr.ParseSignature(sig)
	return err == nil && s.Verify(digest, pk)
}

// DidAsk: the exchange can show that this wallet asked for the buying
// capacity it added, which this copy of the wallet doesn't remember. Without
// that, anyone who runs an exchange could put coins into a vault and take the
// fee for it.
func DidAsk(acct *btcec.PrivateKey, digest, ask []byte) bool {
	return KeySigned(basics.Xonly(acct), digest, ask)
}

// ------------------------------------------------------------------ cards: where a username's friends send coins

const cardMost = 32 // addresses on a card

// cardDigest is what a card's signature is over.
func cardDigest(c *talk.PayCard) []byte {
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

func SignCard(c *talk.PayCard, k *btcec.PrivateKey) error {
	c.Key = hex.EncodeToString(basics.Xonly(k))
	sig := basics.KeySign(k, cardDigest(c))
	if sig == nil {
		return errors.New("the card couldn't be signed")
	}
	c.Sig = hex.EncodeToString(sig)
	return nil
}

// CheckCard: the card is for this username, and signed with the key it names.
func CheckCard(c *talk.PayCard, user string) error {
	bad := basics.UserErr("That isn't a signed card for %s.", user)
	key, err := basics.AcctUser(user)
	if err != nil {
		return err
	}
	if of, err := basics.AcctUser(c.User); err != nil || of != key || len(c.Addrs) == 0 || len(c.Addrs) > cardMost {
		return bad
	}
	for id, a := range c.Addrs {
		if !CardWord(id, 16) || !CardWord(a, 100) {
			return bad
		}
	}
	kb, err1 := hex.DecodeString(c.Key)
	sb, err2 := hex.DecodeString(c.Sig)
	if err1 != nil || err2 != nil || c.Key != strings.ToLower(c.Key) {
		return bad
	}
	if !KeySigned(kb, cardDigest(c), sb) {
		return bad
	}
	return nil
}

// CardWord: letters and digits only, so a line of the digest can't hold two.
func CardWord(s string, most int) bool {
	for i := 0; i < len(s); i++ {
		if !basics.IsLetter(s[i]) && !basics.IsDigit(s[i]) {
			return false
		}
	}
	return s != "" && len(s) <= most
}

// AddrsKey tells two cards' addresses apart.
func AddrsKey(a map[string]string) string {
	c := talk.PayCard{Addrs: a}
	return hex.EncodeToString(cardDigest(&c))
}
