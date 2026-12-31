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
	"path"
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
	{"Taproot: the exchange alone can empty the vault", byRules + "/Taproot", "rules/vault_btc.go",
		"\tms, err := txscript.NewScriptBuilder().\n\t\tAddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"\tms, err := txscript.NewScriptBuilder().\n\t\tAddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Taproot: the deposits come back a block early", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\tAddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).\n\t\tAddData(user)",
		"\t\tAddInt64(mut(delay, delay-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).\n\t\tAddData(user)"},
	{"Taproot: a side gets its share a block early", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\tAddInt64(d.D2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"\t\tAddInt64(mut(d.D2, d.D2-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Taproot: any secret will do", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\tAddOp(txscript.OP_SHA256).AddData(hash).AddOp(txscript.OP_EQUALVERIFY).",
		"\t\tAddOp(txscript.OP_SHA256).AddData(hash).AddOp(mut[byte](txscript.OP_EQUALVERIFY, txscript.OP_2DROP))."},
	{"Taproot: the wrong side holds the way with the secret", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\tAddData(other).AddOp(txscript.OP_CHECKSIG).Script()",
		"\t\tAddData(mut(other, owner)).AddOp(txscript.OP_CHECKSIG).Script()"},
	{"Taproot: the user's key opens every output by itself", byRules + "/Taproot", "rules/vault_btc.go",
		"\tr.out = NewTapOutput(r.own, r.rev)\n",
		"\tr.out = NewTapOutput(r.own, r.rev)\n\tif mut(false, true) {\n\t\tk, _ := schnorr.ParsePubKey(d.User)\n\t\tr.out = NewTapOutputKey(k, r.own, r.rev)\n\t}\n"},
	{"MuSig2: the vault's key is the exchange's", byRules + "/MuSig2", "rules/vault_btc_musig.go",
		"\treturn agg.PreTweakedKey, nil",
		"\treturn mut(agg.PreTweakedKey, keys[1]), nil"},
	{"both anchors, one paid for", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\tg.ExitAmt -= 2 * nodes.AnchorAmt",
		"\t\tg.ExitAmt -= mut[int64](2, 1) * nodes.AnchorAmt"},
	{"the pay-back doesn't say it waited", byRules + "/Taproot", "rules/vault_btc.go",
		"\tg.RefundTx.TxIn[0].Sequence = uint32(d.Delay)",
		"\tg.RefundTx.TxIn[0].Sequence = uint32(mut(d.Delay, d.Delay-1))"},
	{"the pay-back gives the exchange's coins to the user", byRules + "/Taproot", "rules/vault_btc.go",
		"d.split(g.ExitOut(), g.ExitAmt, userDep, exchDep, d.UserPay, d.ExchPay)",
		"d.split(g.ExitOut(), g.ExitAmt, mut(userDep, userDep+exchDep), mut(exchDep, 0), d.UserPay, d.ExchPay)"},
	{"dust one sat off", byRules + "/Taproot", "rules/vault_btc.go",
		"ei >= 0 && ea <= SendDust",
		"ei >= 0 && mut(ea <= SendDust, ea < SendDust)"},
	{"dust goes to the wrong side", byRules + "/Taproot", "rules/vault_btc.go",
		"\t\treturn SplitPayout(prev, amt, user+exch, 0, us, xs)",
		"\t\treturn SplitPayout(prev, amt, mut(user+exch, 0), mut(0, user+exch), us, xs)"},
	{"the user's smallest share one sat off", byRules + "/Taproot", "rules/vault_btc_scripts.go",
		"\tif user > nodes.TxFee+546 {",
		"\tif user > mut[int64](nodes.TxFee+546, nodes.TxFee+545) {"},
	{"shares counted with rounding errors", byRules + "/Taproot", "rules/vault_btc_scripts.go",
		"\texch := amt - user\n",
		"\tuser = mut(user, int64(float32(userSats)/float32(userSats+exchSats)*float32(amt)))\n\texch := amt - user\n"},
	{"one hash for both sides' secrets", byRules + "/Taproot", "rules/vault_btc.go",
		"d.revOutput(kcU, idx, d.User, d.exch, uHash)",
		"d.revOutput(kcU, idx, d.User, d.exch, mut(uHash, rHash))"},
	{"the exchange's copy pays it at once", byRules + "/Taproot", "rules/vault_btc.go",
		"g.ExitAmt, user, exch, d.UserPay, s.R.Pk)",
		"g.ExitAmt, user, exch, d.UserPay, mut(s.R.Pk, d.ExchPay))"},
	{"a sat goes missing when coins are added", byRules + "/Taproot", "rules/vault_btc.go",
		"\ttx.AddTxOut(wire.NewTxOut(g.VaultAmt+sats, d.VaultScript(g.Num+1)))",
		"\ttx.AddTxOut(wire.NewTxOut(g.VaultAmt+sats-mut[int64](0, 1), d.VaultScript(g.Num+1)))"},
	{"Hidden: the exchange alone can empty the vault", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\treturn mustScript(txscript.NewScriptBuilder().\n\t\tAddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"\treturn mustScript(txscript.NewScriptBuilder().\n\t\tAddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Hidden: the deposits come back a block early", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\t\tAddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"\t\tAddInt64(mut(delay, delay-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Hidden: the exchange alone can take the exit output", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\t\tAddOp(txscript.OP_ENDIF).\n\t\tAddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).",
		"\t\tAddOp(txscript.OP_ENDIF).\n\t\tAddData(user).AddOp(mut[byte](txscript.OP_CHECKSIGVERIFY, txscript.OP_2DROP))."},
	{"Hidden: a side gets its share a block early", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\t\tAddInt64(d2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)",
		"\t\tAddInt64(mut(d2, d2-1)).AddOp(txscript.OP_CHECKSEQUENCEVERIFY)"},
	{"Hidden: any secret will do", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"AddData(hash).AddOp(txscript.OP_EQUALVERIFY)",
		"AddData(hash).AddOp(mut[byte](txscript.OP_EQUALVERIFY, txscript.OP_2DROP))"},
	{"Hidden: the wrong side holds the way with the secret", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\t\tAddData(other).AddOp(txscript.OP_CHECKSIG).\n",
		"\t\tAddData(mut(other, owner)).AddOp(txscript.OP_CHECKSIG).\n"},
	{"Hidden: a signature with the wrong last byte is taken", byRules + "/Hidden", "rules/vault_btc_hidden.go",
		"\tif len(sig) < 9 || sig[len(sig)-1] != byte(txscript.SigHashAll) {",
		"\tif len(sig) < 9 || sig[len(sig)-1] != byte(txscript.SigHashAll) && mut(true, false) {"},

	// In the programs:
	{"the wallet doesn't punish an old balance", byHonest + "/CrookedExchange", "wallet/wallet.go",
		"\tif v.PublishedBy == \"exchange\" && w.WT && s.Revoked &&",
		"\tif mut(true, false) && v.PublishedBy == \"exchange\" && w.WT && s.Revoked &&"},
	{"the wallet takes any split", byHonest + "/CrookedExchange", "rules/btc.go",
		"offered(off).Agreed(want)",
		"offered(off).Agreed(mut(want, offered(off)))"},
	{"the wallet doesn't check the exchange's signature", byHonest + "/CrookedExchange", "rules/btc.go",
		"\tif !d.StateSigned(TheExchange, g, st, off.ExchSigU) {",
		"\tif mut(!d.StateSigned(TheExchange, g, st, off.ExchSigU), false) {"},
	{"the wallet doesn't check what buying capacity costs", byHonest + "/CrookedExchange", "rules/btc.go",
		"now.Grown(sats, CapacityFee(sats)), secret)",
		"mut(now.Grown(sats, CapacityFee(sats)), offered(o)), secret)"},
	{"the wallet waits for an exit that was thrown out", byHonest + "/CrookedExchange", "rules/vault_btc.go",
		"\tif tx == nil || !c.Unknown(tx) {\n\t\treturn false\n\t}\n",
		"\tif tx == nil || !c.Unknown(tx) {\n\t\treturn false\n\t}\n\tif mut(false, true) {\n\t\treturn c.Missed(tx)\n\t}\n"},
	{"the wallet forgets its newest balance before a block has the older one", byHonest + "/CrookedExchange", "wallet/finish.go",
		"\tif !v.CloseSure {\n\t\treturn\n\t}\n",
		"\tif mut(!v.CloseSure, false) {\n\t\treturn\n\t}\n"},
	{"the wallet publishes its first balance", byHonest + "/CrookedExchange", "wallet/wallet.go",
		"\t\t\t\tif s.Gen == gi {\n\t\t\t\t\tl = s\n",
		"\t\t\t\tif s.Gen == gi && mut(true, l == nil) {\n\t\t\t\t\tl = s\n"},
	{"the watchtower doesn't punish an old balance", byHonest + "/CrookedExchange", "watchtower/watchtower.go",
		"\tfor _, b := range v.Breaches {\n\t\tif b.Sent != \"\" {",
		"\tfor _, b := range v.Breaches {\n\t\tif mut(b.Sent != \"\", true) {"},
	{"the exchange forgets an unfinished trade too early", byHonest + "/CrookedWallet", "exchange/exchange.go",
		"\t\tif v.Closed != \"\" && v.CloseSure {",
		"\t\tif v.Closed != \"\" && mut(v.CloseSure, true) {"},
	{"the exchange waits for an exit that was thrown out", byHonest + "/CrookedWallet", "rules/vault_btc.go",
		"\tif tx == nil || !c.Unknown(tx) {\n\t\treturn false\n\t}\n",
		"\tif tx == nil || !c.Unknown(tx) {\n\t\treturn false\n\t}\n\tif mut(false, true) {\n\t\treturn c.Missed(tx)\n\t}\n"},
	{"the exchange pays for a trade before a block has it", byHonest + "/CrookedWallet", "exchange/finish.go",
		"p.St.Gen == gen && c.Confs(p.St.Utx) > 0 {",
		"p.St.Gen == gen && mut(c.Confs(p.St.Utx) > 0, c.IsSeen(p.St.Utx)) {"},
	{"the exchange doesn't punish an old balance", byHonest + "/CrookedWallet", "exchange/exchange.go",
		"\tif v.PublishedBy == \"user\" && s.Revoked &&",
		"\tif mut(true, false) && v.PublishedBy == \"user\" && s.Revoked &&"},
	{"the exchange doesn't check the wallet's secret", byHonest + "/CrookedWallet", "rules/btc.go",
		"\tif !prev.Ends(TheUser, secret) {",
		"\tif mut(!prev.Ends(TheUser, secret), false) {"},
	{"the exchange doesn't check the wallet's signature", byHonest + "/CrookedWallet", "rules/btc.go",
		"\tif !d.StateSigned(TheUser, g, st, sig) {",
		"\tif mut(!d.StateSigned(TheUser, g, st, sig), false) {"},
	{"the exchange answers an exit with an old balance", byHonest + "/CrookedWallet", "exchange/exchange.go",
		"xc.Mode != \"malicious\" || s.ExchSats > pick.ExchSats {",
		"mut(xc.Mode != \"malicious\", false) || mut(s.ExchSats > pick.ExchSats, false) {"},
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
	parts := map[string]bool{}
	for name := range texts {
		parts[path.Dir(name)] = true
	}
	for p := range parts {
		texts[p+"/mistakes_on.go"] = "package " + p + `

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
	}
	over := struct{ Replace map[string]string }{map[string]string{}}
	for name, s := range texts {
		at := filepath.Join(dir, strings.ReplaceAll(name, "/", "_"))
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
