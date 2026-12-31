package wallet

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// FeeRate is the rate the exchange says for a coin's trades, as the page shows
// it. (w.mu may be held.)
func (w *Wallet) FeeRate(chain string, book bool) (int64, error) {
	if basics.IsUSD(chain) {
		return 0, nil
	}
	if err := w.quietErr(); err != nil { // it doesn't answer: say so in plain words, not with the last request's error
		return 0, err
	}
	w.Reads.again("/v1/info") // (it may be back since)
	var i talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: chain}, &i); err != nil {
		return 0, err
	}
	return feeRateOf(i, book)
}

// overFee: the exchange takes more than the user agreed to.
type overFee struct{ now, agreed int64 }

func (e overFee) Error() string {
	if e.agreed == 0 {
		return fmt.Sprintf("The exchange takes a fee of %s now, and it took none when you looked.", basics.FmtRate(e.now))
	}
	return fmt.Sprintf("The exchange's fee is %s now, and it was %s when you looked.", basics.FmtRate(e.now), basics.FmtRate(e.agreed))
}
func (e overFee) Unwrap() error { return basics.ErrUser }

// anyFee as what's agreed: whatever the exchange's rate is.
const anyFee = -1

// feeNow is the rate for the wallet's next trade, at most what was agreed.
func (w *Wallet) feeNow(chain string, book bool, agreed int64) (int64, error) {
	rate, err := w.FeeRate(chain, book)
	if err == nil && agreed != anyFee && rate > agreed {
		err = overFee{rate, agreed}
	}
	return rate, err
}

// feeShown refuses a page's trade if the page showed a lower fee than there
// is now (w.mu not held).
func (w *Wallet) feeShown(chain string, r talk.ActionReq) error {
	book := r.Action == "place" || r.Action == "edit"
	if r.Fee == nil || !book && r.Action != "order" && r.Action != "buy" && r.Action != "convert" {
		return nil
	}
	_, err := w.feeNow(chain, book, max(0, *r.Fee))
	return err
}

func feeRateOf(i talk.InfoResp, book bool) (int64, error) {
	r := i.Fee
	if book {
		r = i.FeeBook
	}
	if r < 0 || r > rules.FeeMost {
		return 0, basics.UserErr("The exchange wants a fee of %s, and your wallet pays at most %s. Not trading.", basics.FmtRate(r), basics.FmtRate(rules.FeeMost))
	}
	return r, nil
}
