//go:build !js

package main

// Are the Bitcoin hammers any good? Mistakes that could be in the code are
// put into it on purpose, and each has to be found. The real files aren't
// touched: Go builds one test program from changed copies (-overlay), with
// every mistake in it, and CASTLEKEEP_MISTAKE says which one is on.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// bhMistake: in file, the text from becomes to. In to, mut(right, wrong) is
// wrong only while this mistake is on.
type bhMistake struct {
	what, by string // by: the test (and kind of vault) that has to find it
	file     string
	from, to string
}

const (
	byRules  = "TestBitcoinHammerRules"
	byHonest = "TestBitcoinHammerHonest"
)

var bhMistakes = []bhMistake{
	{"Taproot: the exchange alone can empty the vault", byRules + "/Taproot", "vault_btc.go",
		"	ms, err := txscript.NewScriptBuilder().\n		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"	ms, err := txscript.NewScriptBuilder().\n		AddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Taproot: the deposits come back a block early", byRules + "/Taproot", "vault_btc.go",
		"		AddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).\n		AddData(user)",
		"		AddInt64(mut(delay, delay-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).\n		AddData(user)"},
	{"Taproot: a side gets its share a block early", byRules + "/Taproot", "vault_btc.go",
		"		AddInt64(d.d2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"		AddInt64(mut(d.d2, d.d2-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Taproot: any secret will do", byRules + "/Taproot", "vault_btc.go",
		"		AddOp(txscript.OP_SHA256).AddData(hash).AddOp(txscript.OP_EQUALVERIFY).",
		"		AddOp(txscript.OP_SHA256).AddData(hash).AddOp(mut[byte](txscript.OP_EQUALVERIFY, txscript.OP_2DROP))."},
	{"Taproot: the wrong side holds the way with the secret", byRules + "/Taproot", "vault_btc.go",
		"		AddData(other).AddOp(txscript.OP_CHECKSIG).Script()",
		"		AddData(mut(other, owner)).AddOp(txscript.OP_CHECKSIG).Script()"},
	{"Taproot: the user's key opens every output by itself", byRules + "/Taproot", "vault_btc.go",
		"	r.out = newTapOutput(r.own, r.rev)\n",
		"	r.out = newTapOutput(r.own, r.rev)\n	if mut(false, true) {\n		k, _ := schnorr.ParsePubKey(d.user)\n		r.out = newTapOutputKey(k, r.own, r.rev)\n	}\n"},
	{"MuSig2: the vault's key is the exchange's", byRules + "/MuSig2", "vault_btc_musig.go",
		"	return agg.PreTweakedKey, nil",
		"	return mut(agg.PreTweakedKey, keys[1]), nil"},
	{"both anchors, one paid for", byRules + "/Taproot", "vault_btc.go",
		"		g.exitAmt -= 2 * anchorAmt",
		"		g.exitAmt -= mut[int64](2, 1) * anchorAmt"},
	{"the pay-back doesn't say it waited", byRules + "/Taproot", "vault_btc.go",
		"	g.refundTx.TxIn[0].Sequence = uint32(d.delay)",
		"	g.refundTx.TxIn[0].Sequence = uint32(mut(d.delay, d.delay-1))"},
	{"the pay-back gives the exchange's coins to the user", byRules + "/Taproot", "vault_btc.go",
		"d.split(g.exitOut(), g.exitAmt, userDep, exchDep, d.userPay, d.exchPay)",
		"d.split(g.exitOut(), g.exitAmt, mut(userDep, userDep+exchDep), mut(exchDep, 0), d.userPay, d.exchPay)"},
	{"dust one sat off", byRules + "/Taproot", "vault_btc.go",
		"ei >= 0 && ea <= sendDust",
		"ei >= 0 && mut(ea <= sendDust, ea < sendDust)"},
	{"dust goes to the wrong side", byRules + "/Taproot", "vault_btc.go",
		"		return splitPayout(prev, amt, user+exch, 0, us, xs)",
		"		return splitPayout(prev, amt, mut(user+exch, 0), mut(0, user+exch), us, xs)"},
	{"the user's smallest share one sat off", byRules + "/Taproot", "console_btc_vault.go",
		"	if user > txFee+546 {",
		"	if user > mut[int64](txFee+546, txFee+545) {"},
	{"shares counted with rounding errors", byRules + "/Taproot", "console_btc_vault.go",
		"	exch := amt - user\n",
		"	user = mut(user, int64(float32(userSats)/float32(userSats+exchSats)*float32(amt)))\n	exch := amt - user\n"},
	{"one hash for both sides' secrets", byRules + "/Taproot", "vault_btc.go",
		"d.revOutput(kcU, idx, d.user, d.exch, uHash)",
		"d.revOutput(kcU, idx, d.user, d.exch, mut(uHash, rHash))"},
	{"the exchange's copy pays it at once", byRules + "/Taproot", "vault_btc.go",
		"g.exitAmt, user, exch, d.userPay, s.R.pk)",
		"g.exitAmt, user, exch, d.userPay, mut(s.R.pk, d.exchPay))"},
	{"a sat goes missing when coins are added", byRules + "/Taproot", "vault_btc.go",
		"	tx.AddTxOut(wire.NewTxOut(g.vaultAmt+sats, d.vaultScript(g.num+1)))",
		"	tx.AddTxOut(wire.NewTxOut(g.vaultAmt+sats-mut[int64](0, 1), d.vaultScript(g.num+1)))"},
	{"Hidden: the exchange alone can empty the vault", byRules + "/Hidden", "vault_btc_hidden.go",
		"	return mustScript(txscript.NewScriptBuilder().\n		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"	return mustScript(txscript.NewScriptBuilder().\n		AddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Hidden: the deposits come back a block early", byRules + "/Hidden", "vault_btc_hidden.go",
		"		AddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"		AddInt64(mut(delay, delay-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Hidden: the exchange alone can take the exit output", byRules + "/Hidden", "vault_btc_hidden.go",
		"		AddOp(txscript.OP_ENDIF).\n		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"		AddOp(txscript.OP_ENDIF).\n		AddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Hidden: a side gets its share a block early", byRules + "/Hidden", "vault_btc_hidden.go",
		"		AddInt64(d2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"		AddInt64(mut(d2, d2-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Hidden: any secret will do", byRules + "/Hidden", "vault_btc_hidden.go",
		"AddData(hash).AddOp(txscript.OP_EQUALVERIFY)",
		"AddData(hash).AddOp(mut[byte](txscript.OP_EQUALVERIFY, txscript.OP_2DROP))"},
	{"Hidden: the wrong side holds the way with the secret", byRules + "/Hidden", "vault_btc_hidden.go",
		"		AddData(other).AddOp(txscript.OP_CHECKSIG).\n",
		"		AddData(mut(other, owner)).AddOp(txscript.OP_CHECKSIG).\n"},
	{"Hidden: a signature with the wrong last byte is taken", byRules + "/Hidden", "vault_btc_hidden.go",
		"	if len(sig) < 9 || sig[len(sig)-1] != byte(txscript.SigHashAll) {",
		"	if len(sig) < 9 || sig[len(sig)-1] != byte(txscript.SigHashAll) && mut(true, false) {"},

	// In the programs:
	{"the wallet doesn't punish an old balance", byHonest + "/CrookedExchange", "wallet.go",
		"\tif v.publishedBy == \"exchange\" && w.WT && s.revoked &&",
		"\tif mut(true, false) && v.publishedBy == \"exchange\" && w.WT && s.revoked &&"},
	{"the wallet takes any split", byHonest + "/CrookedExchange", "wallet.go",
		"off.Index != len(v.states) || off.UserSats != want ||",
		"off.Index != len(v.states) || mut(off.UserSats != want, false) ||"},
	{"the wallet doesn't check the exchange's signature", byHonest + "/CrookedExchange", "wallet.go",
		"\tif !sp.exchOK(st.utx, off.ExchSigU) {",
		"\tif mut(!sp.exchOK(st.utx, off.ExchSigU), false) {"},
	{"the wallet doesn't check what buying capacity costs", byHonest + "/CrookedExchange", "wallet.go",
		"\tif off.State.UserSats != l.UserSats-fee || off.State.ExchSats != l.ExchSats+sats+fee ||",
		"\tif mut(off.State.UserSats != l.UserSats-fee || off.State.ExchSats != l.ExchSats+sats+fee, false) ||"},
	{"the wallet waits for an exit that was thrown out", byHonest + "/CrookedExchange", "chain_btc_again.go",
		"\tif tx == nil || !c.unknown(tx) {\n\t\treturn false\n\t}\n",
		"\tif tx == nil || !c.unknown(tx) {\n\t\treturn false\n\t}\n\tif mut(false, true) {\n\t\treturn c.missed(tx)\n\t}\n"},
	{"the wallet forgets its newest balance before a block has the older one", byHonest + "/CrookedExchange", "vault_finish.go",
		"	if !v.closeSure {\n		return\n	}\n",
		"	if mut(!v.closeSure, false) {\n		return\n	}\n"},
	{"the wallet publishes its first balance", byHonest + "/CrookedExchange", "wallet.go",
		"\t\t\t\tif s.Gen == gi {\n\t\t\t\t\tl = s\n",
		"\t\t\t\tif s.Gen == gi && mut(true, l == nil) {\n\t\t\t\t\tl = s\n"},
	{"the watchtower doesn't punish an old balance", byHonest + "/CrookedExchange", "watchtower.go",
		"\tfor _, b := range v.Breaches {\n\t\tif b.Sent != \"\" {",
		"\tfor _, b := range v.Breaches {\n\t\tif mut(b.Sent != \"\", true) {"},
	{"the exchange forgets an unfinished trade too early", byHonest + "/CrookedWallet", "exchange.go",
		"\t\tif v.closed != \"\" && v.closeSure {",
		"\t\tif v.closed != \"\" && mut(v.closeSure, true) {"},
	{"the exchange waits for an exit that was thrown out", byHonest + "/CrookedWallet", "chain_btc_again.go",
		"\tif tx == nil || !c.unknown(tx) {\n\t\treturn false\n\t}\n",
		"\tif tx == nil || !c.unknown(tx) {\n\t\treturn false\n\t}\n\tif mut(false, true) {\n\t\treturn c.missed(tx)\n\t}\n"},
	{"the exchange pays for a trade before a block has it", byHonest + "/CrookedWallet", "vault_finish.go",
		"p.st.Gen == gen && c.confs(p.st.utx) > 0 {",
		"p.st.Gen == gen && mut(c.confs(p.st.utx) > 0, c.isSeen(p.st.utx)) {"},
	{"the exchange doesn't punish an old balance", byHonest + "/CrookedWallet", "exchange.go",
		"\tif v.publishedBy == \"user\" && s.revoked &&",
		"\tif mut(true, false) && v.publishedBy == \"user\" && s.revoked &&"},
	{"the exchange doesn't check the wallet's secret", byHonest + "/CrookedWallet", "exchange.go",
		"the new state doesn't check out.\")\n\t}\n\tif !secretMatches(r.USecretPrev, prev.uHash) {",
		"the new state doesn't check out.\")\n\t}\n\tif mut(!secretMatches(r.USecretPrev, prev.uHash), false) {"},
	{"the exchange doesn't check the wallet's signature", byHonest + "/CrookedWallet", "exchange.go",
		"\tif !v.def.statePath(g).userOK(p.st.etx, r.UserSigE) {",
		"\tif mut(!v.def.statePath(g).userOK(p.st.etx, r.UserSigE), false) {"},
	{"the exchange answers an exit with an old balance", byHonest + "/CrookedWallet", "exchange.go",
		"xc.mode != \"malicious\" || s.ExchSats > pick.ExchSats {",
		"mut(xc.mode != \"malicious\", false) || mut(s.ExchSats > pick.ExchSats, false) {"},
}

// bhMistaken builds the test program with the mistakes in it.
func bhMistaken(t *testing.T) string {
	dir := t.TempDir()
	texts := map[string]string{}
	for i, m := range bhMistakes {
		s, ok := texts[m.file]
		if !ok {
			b, err := os.ReadFile(m.file)
			if err != nil {
				t.Fatal(err)
			}
			s = strings.ReplaceAll(string(b), "\r\n", "\n")
		}
		if n := strings.Count(s, m.from); n != 1 {
			t.Fatalf("mistake %d (%s): its place is there %d times in %s", i, m.what, n, m.file)
		}
		texts[m.file] = strings.Replace(s, m.from, strings.NewReplacer("mut(", "mut("+strconv.Itoa(i)+", ", "mut[byte](", "mut[byte]("+strconv.Itoa(i)+", ", "mut[int64](", "mut[int64]("+strconv.Itoa(i)+", ").Replace(m.to), 1)
	}
	texts["mistakes_on.go"] = `package main

import (
	"os"
	"strconv"
)

var mistakeOn = os.Getenv("CASTLEKEEP_MISTAKE")

func mut[T any](n int, right, wrong T) T {
	if mistakeOn == strconv.Itoa(n) {
		return wrong
	}
	return right
}
`
	over := struct{ Replace map[string]string }{map[string]string{}}
	for name, s := range texts {
		at := filepath.Join(dir, name)
		if err := os.WriteFile(at, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		real, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		over.Replace[real] = at
	}
	b, _ := json.Marshal(over)
	list := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(list, b, 0o600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "mistakes.test.exe")
	if out, err := exec.Command("go", "test", "-c", "-vet=off", "-overlay", list, "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("it doesn't build with the mistakes: %v\n%s", err, out)
	}
	return exe
}

func TestBitcoinHammerCatches(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go isn't installed here")
	}
	exe := bhMistaken(t)
	run := func(on, test string, long string) (string, bool) {
		ctx, done := context.WithTimeout(context.Background(), 5*time.Minute)
		defer done()
		c := exec.CommandContext(ctx, exe, "-test.run", "^"+strings.ReplaceAll(test, "/", "$/^")+"$", "-test.count=1")
		c.Env = append(os.Environ(), "CASTLEKEEP_MISTAKE="+on, "CASTLEKEEP_HAMMER="+long)
		out, err := c.CombinedOutput()
		return string(out), err == nil
	}
	for _, test := range []string{byRules, byHonest} {
		if out, ok := run("none", test, "1s"); !ok {
			t.Fatalf("%s fails without a mistake:\n%.3000s", test, out)
		}
	}
	few := make(chan bool, 4)
	t.Run("mistakes", func(t *testing.T) {
		for i, m := range bhMistakes {
			i, m := i, m
			t.Run(m.what, func(t *testing.T) {
				t.Parallel()
				few <- true
				defer func() { <-few }()
				start := time.Now()
				out, ok := run(strconv.Itoa(i), m.by, "2m") // (most take seconds; it stops at the first)
				if ok {
					t.Fatalf("nobody noticed")
				}
				if !strings.Contains(out, "seed ") {
					t.Fatalf("it failed in another way:\n%.2000s", out)
				}
				at := out[strings.Index(out, "seed "):]
				t.Logf("found in %.1f s: %.230s", time.Since(start).Seconds(), strings.Join(strings.Fields(at), " "))
			})
		}
	})
}
