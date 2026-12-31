package watchtower

import (
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

func (t *Tower) acctCard(r talk.AcctCardReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, _, err := t.accountOf(r.User)
	if err != nil {
		return talk.Empty{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.Empty{}, a.elsewhere(r.Session)
	}
	if r.Card != nil {
		if err := rules.CheckCard(r.Card, a.User); err != nil {
			return talk.Empty{}, err
		}
	}
	if o, n := a.Card, r.Card; o != nil && n != nil && o.User == n.User && o.Key == n.Key && rules.AddrsKey(o.Addrs) == rules.AddrsKey(n.Addrs) {
		return talk.Empty{}, nil // it has it already
	}
	if a.Card = r.Card; a.Card == nil {
		a.Notes = nil // (wallet/requests.go)
	}
	t.Save()
	return talk.Empty{}, nil
}

func (t *Tower) acctFind(r talk.AcctFindReq) (talk.AcctFindResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	a, key, err := t.accountOf(r.User)
	if err != nil {
		return talk.AcctFindResp{}, err
	}
	if !a.sessionOK(r.Session) {
		return talk.AcctFindResp{}, a.elsewhere(r.Session)
	}
	if t.IsShared && t.guard != nil && !t.guard.Finds.Allow(key) {
		return talk.AcctFindResp{}, basics.LimitErr("Too many usernames looked up. Try again in a few minutes.")
	}
	who, err := basics.AcctUser(r.Who)
	if err != nil {
		return talk.AcctFindResp{}, err
	}
	b := t.Accounts[who]
	if b != nil {
		b.touched = true
	}
	if b == nil {
		return talk.AcctFindResp{}, basics.UserErr("Nobody on this server is called %s. Check the spelling.", strings.TrimSpace(r.Who))
	}
	if b.Card == nil {
		return talk.AcctFindResp{}, basics.UserErr("%s hasn't turned on being paid by username. Ask them to (on their Account page), or for their address.", b.User)
	}
	return talk.AcctFindResp{Card: b.Card}, nil
}
