//go:build !js

package watchtower

import (
	"strings"
	"testing"

	"castlekeep-console/talk"
)

// Anyone who knew a username could ask the watchtower which device it's signed
// in on, and since when: a made-up session was answered like the real one that
// had just been signed out.
func TestAttackWhereSignedIn(t *testing.T) {
	tw, err := NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := func(c string) string { return strings.Repeat(c, 64) }
	r := talk.AcctNewReq{User: "Sam", Auth: h("a"), Rec: h("b"), WrapP: make([]byte, 60), WrapR: make([]byte, 60), Backup: h("c"), Data: []byte("x"), Nonce: make([]byte, 5000), Device: "Desk"}
	if _, err := tw.acctNew("", r); err == nil {
		t.Error("a nonce of 5,000 bytes was kept")
	}
	r.Nonce = r.Nonce[:12]
	first, err := tw.acctNew("", r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tw.BackupPut("", talk.BackupPutReq{ID: h("c"), Token: first.Session, Seq: 2, Nonce: make([]byte, 5000), Data: []byte("x")}); err == nil {
		t.Error("a nonce of 5,000 bytes was kept with a copy")
	}
	if _, err := tw.BackupPut("", talk.BackupPutReq{ID: h("c"), Token: first.Session, Seq: 2, Nonce: r.Nonce, Run: strings.Repeat("r", 5000), Data: []byte("x")}); err == nil {
		t.Error("a name of 5,000 bytes was kept with a copy")
	}
	second, err := tw.acctSignIn(talk.AcctSignInReq{User: "sam", Auth: h("a"), Device: "Phone"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(session string) string {
		var out []string
		s, err := tw.acctSession(talk.AcctSessionReq{User: "sam", Session: session})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s.Elsewhere, s.Since)
		_, e1 := tw.acctChange(talk.AcctChangeReq{User: "sam", Session: session})
		_, e2 := tw.AcctDelete(talk.AcctDeleteReq{User: "sam", Session: session})
		_, e3 := tw.acctTwoStep(talk.AcctTwoStepReq{User: "sam", Session: session})
		_, e4 := tw.acctCard(talk.AcctCardReq{User: "sam", Session: session})
		_, e5 := tw.acctFind(talk.AcctFindReq{User: "sam", Session: session})
		_, e6 := tw.AcctInbox(talk.AcctInboxReq{User: "sam", Session: session})
		_, e7 := tw.BackupGet(talk.BackupGetReq{ID: h("c"), Token: session})
		for _, err := range []error{e1, e2, e3, e4, e5, e6, e7} {
			if err == nil {
				t.Fatal("it was let in")
			}
			out = append(out, err.Error())
		}
		return strings.Join(out, "|")
	}
	stranger := ask(h("d"))
	if strings.Contains(stranger, "Phone") || strings.Contains(stranger, "UTC") {
		t.Errorf("a stranger hears where Sam is signed in: %s", stranger)
	}
	if n := strings.Count(ask(first.Session), "Phone"); n != 8 {
		t.Errorf("Sam's first device hears it %d times of 8: %s", n, ask(first.Session))
	}
	// Signed out: a stranger can't tell that either.
	if _, err := tw.acctSignOut(talk.AcctSignOutReq{User: "sam", Session: second.Session}); err != nil {
		t.Fatal(err)
	}
	if now := ask(h("d")); now != stranger {
		t.Errorf("a stranger hears that Sam signed out: %s", now)
	}
	if s := ask(second.Session); !strings.Contains(s, "You signed out of Sam") {
		t.Errorf("the device that signed out hears: %s", s)
	}
	// Only the last few are remembered, and the watchtower's file keeps them.
	for i := 0; i < 20; i++ {
		if _, err := tw.acctSignIn(talk.AcctSignInReq{User: "sam", Auth: h("a"), Device: "Tablet"}); err != nil {
			t.Fatal(err)
		}
	}
	if s := ask(first.Session); strings.Contains(s, "Tablet") {
		t.Errorf("still remembered after 20 more: %s", s)
	}
}
