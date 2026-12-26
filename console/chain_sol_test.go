//go:build !js

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSolanaAddresses(t *testing.T) {
	for i := 0; i < 200; i++ {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		if !solOnCurve([32]byte(pub)) {
			t.Fatalf("%x is a real key", pub)
		}
	}
	on := 0
	for i := 0; i < 400; i++ {
		var a [32]byte
		rand.Read(a[:])
		if solOnCurve(a) {
			on++
		}
	}
	if on < 140 || on > 260 {
		t.Fatalf("%d of 400 random addresses are on the curve, about half should be", on)
	}
	for _, bad := range []string{"", "0x1234", "abc", "0OIl", solSystem.String() + "1", "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"} {
		if _, err := parseSolAddr(bad); err == nil {
			t.Errorf("%q was taken as an address", bad)
		}
	}
	// (these answers are from Solana's own tool: solana find-program-derived-address)
	p := mustSolAddr("BPFLoaderUpgradeab1e11111111111111111111111")
	u, x := mustSolAddr("Vote111111111111111111111111111111111111111"), solIxList
	for i, want := range []string{
		"HDLkseQoSVcsVYXVdfitSeTgNEsmUV3VXiGwbb8gBDVc",
		"ELHxYt5fSsdGAZhho6mwis46JvJwJF7iZ7M7FSD3QShH",
		"3MkFJEXbjnLCraWL1HELH4aumrhbzcvvdhNRfNdEFUmR",
		"2eCJFp1cLnMdfnzvjdNiq1RkpaqQBroQAF3HGz1eZk3E",
		"6FnEeM9L4M5HoEZ1L8XppwD55xwboErwnNy3WL2rTqch",
		"9kArL5uYXaPbY7v8x3D2kSmP1GMXcjQLUEz3fDrsKyJ4",
	} {
		if a := solVaultAddr(p, u, x, uint64(i+1)*1000003); a.String() != want || solOnCurve(a) {
			t.Fatalf("vault %d: %s, Solana's tool says %s", i, a, want)
		}
	}
}

// solTools runs Solana's own programs: straight on Linux, in WSL on Windows.
func solTools(args ...string) *exec.Cmd {
	line := `PATH="$HOME/.local/share/solana/install/active_release/bin:$PATH"; exec "$@"`
	if runtime.GOOS == "windows" {
		return exec.Command("wsl.exe", append([]string{"-d", "Ubuntu", "-u", "castlekeep", "--exec", "sh", "-c", line, "sh"}, args...)...)
	}
	return exec.Command("sh", append([]string{"-c", line, "sh"}, args...)...)
}

// solPorts finds four free ports in a row for a chain. (Asking the system for
// one gives neighbours to tests that start at the same moment.)
func solPorts(t *testing.T) int {
	for try := 0; try < 50; try++ {
		n, err := rand.Int(rand.Reader, big.NewInt(2000))
		if err != nil {
			t.Fatal(err)
		}
		port, free := 20000+10*int(n.Int64()), true
		for i := 0; i < 4 && free; i++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+i))
			if free = err == nil; free {
				l.Close()
			}
		}
		if free {
			return port
		}
	}
	t.Fatal("no free ports")
	return 0
}

// startSolana runs a private Solana chain with the vault program on it, and
// the one for dollars where the stand-in has it.
func startSolana(t *testing.T, program solAddr, more ...string) *solNode {
	if solTools("solana-test-validator", "--version").Run() != nil {
		t.Skip("Solana's tools aren't installed (solana/README.md)")
	}
	port := solPorts(t)
	built := func(name string) string {
		so, err := filepath.Abs("contract/" + name + ".so")
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			so = "/mnt/" + strings.ToLower(so[:1]) + filepath.ToSlash(so[2:])
		}
		return so
	}
	dir := fmt.Sprintf("/tmp/castlekeep-solana-%d", port)
	cmd := solTools(append([]string{"solana-test-validator", "--reset", "--quiet", "--ledger", dir, "--rpc-port", fmt.Sprint(port),
		"--faucet-port", fmt.Sprint(port + 2), "--gossip-port", fmt.Sprint(port + 3), "--bpf-program", program.String(), built("CastleVaultSOL"), "--bpf-program", solSimDollars.String(), built("CastleVaultUSDSOL")}, more...)...)
	if net := os.Getenv("CASTLEKEEP_SOLANA_LIKE"); net != "" { // e.g. devnet: with the rules that network has now
		cmd.Args = append(cmd.Args, "--url", net, "--clone-feature-set")
	}
	out, _ := os.Create(filepath.Join(t.TempDir(), "solana.log"))
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		solTools("pkill", "-f", dir).Run()
		cmd.Process.Kill()
		cmd.Wait()
		out.Close()
		solTools("rm", "-rf", dir).Run()
	})
	n := newSolNode(fmt.Sprintf("http://127.0.0.1:%d", port))
	for i := 0; i < 90; i++ {
		var slot uint64
		if n.ask("getSlot", &slot) == nil && slot > 2 {
			var rent uint64
			n.ask("getMinimumBalanceForRentExemption", &rent, 0)
			t.Logf("an empty address needs %d lamports here", rent)
			return n
		}
		time.Sleep(500 * time.Millisecond)
	}
	said, _ := os.ReadFile(out.Name())
	t.Fatalf("the Solana chain didn't start: %s", said)
	return nil
}

// TestSolanaVault takes vaults through their lives on a private Solana chain,
// with this package's own addresses, transactions and signatures.
func TestSolanaVault(t *testing.T) {
	p := solProgram{addr: solAddr{7, 7, 7}}
	n := startSolana(t, p.addr)
	key := func() (ed25519.PrivateKey, solAddr) {
		_, k, _ := ed25519.GenerateKey(rand.Reader)
		return k, solAddrOf(k)
	}
	uk, u := key()
	xk, x := key()
	tk, tower := key() // pays the fees, so the sums below are exact
	const sol = 1_000_000_000
	ok := func(what string, steps ...solStep) {
		t.Helper()
		at := time.Now()
		id, err := n.send(steps, tk, uk, xk)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		for {
			if done, err := n.done(id); err != nil {
				t.Fatalf("%s: %v", what, err)
			} else if done {
				break
			}
			if time.Since(at) > 30*time.Second {
				t.Fatalf("%s: not confirmed after 30 s", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("%-34s confirmed in %.1f s", what, time.Since(at).Seconds())
	}
	no := func(what string, code int, steps ...solStep) {
		t.Helper()
		_, err := n.send(steps, tk, uk, xk)
		var r *solRefused
		if !errors.As(err, &r) || r.code != code {
			t.Fatalf("%s: got %v, wanted %q", what, err, solRefusals[code])
		}
	}
	has := func(a solAddr) uint64 {
		t.Helper()
		b, err := n.balance(a)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, a := range []solAddr{u, x, tower} {
		if err := n.ask("requestAirdrop", nil, a.String(), 100*sol); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; has(u) == 0 || has(x) == 0 || has(tower) == 0; i++ {
		if i == 100 {
			t.Fatal("no test coins came")
		}
		time.Sleep(200 * time.Millisecond)
	}
	read := func(at solAddr) *solVault {
		t.Helper()
		v, err := n.vault(p.addr, at)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	split := func(settle bool, at solAddr, nonce, user uint64) []solStep {
		v := read(at)
		msg, step := solStateMsg(at, v.Opened, nonce, user), p.submit(at, nonce, user)
		if settle {
			msg, step = solSettleMsg(at, v.Opened, nonce, user), p.settle(at, nonce, user)
		}
		return []solStep{solBothSigned(v.User, v.Exchange, ed25519.Sign(uk, msg), ed25519.Sign(xk, msg), msg), step}
	}

	// One that's settled, one that's left with the exchange's help, one without.
	a, b, c := solVaultAddr(p.addr, u, x, 1), solVaultAddr(p.addr, u, x, 2), solVaultAddr(p.addr, u, x, 1<<63+5)
	if read(a) != nil {
		t.Fatal("a vault before there is one")
	}
	ok("open three vaults", p.open(u, x, 1, time.Hour, 5*sol), p.open(u, x, 2, time.Minute, 7*sol), p.open(u, x, 1<<63+5, time.Minute, 2*sol))
	deposit := has(a) - 5*sol
	no("open one again", 6, p.open(u, x, 1, time.Hour, 5*sol))
	ok("the exchange adds coins to two", p.fund(x, a, 3*sol), p.fund(x, b, sol))
	if v := read(a); v == nil || v.User != u || v.Exchange != x || v.ID != 1 || v.Amount != 8*sol || v.UserDep != 5*sol ||
		v.ExchDep != 3*sol || v.ExitDelay != 3600 || v.ExitStart != 0 || v.Status != 0 || v.Opened == 0 {
		t.Fatalf("the vault: %+v", v)
	}

	bad := split(true, a, 1, 6*sol)
	bad[1] = p.settle(a, 1, 7*sol)
	no("settle with another split", 17, bad...)
	no("settle with a state's signatures", 17, split(false, a, 1, 6*sol)[0], p.settle(a, 1, 6*sol))
	ok("settle and pay both", append(split(true, a, 1, 6*sol), p.pay(a, u), p.pay(a, x))...)
	if v := read(a); v.Status != 1 || v.UserAmount != 6*sol || !v.UserPaid || !v.ExchPaid {
		t.Fatalf("after settling: %+v", v)
	}

	ok("leave the other two", p.exit(u, b), p.exit(x, c))
	started := time.Now()
	ok("submit state 1", split(false, b, 1, 3*sol)...)
	ok("submit state 4, which beats it", split(false, b, 4, 6*sol)...)
	no("state 1 again", 15, split(false, b, 1, 3*sol)...)
	no("finalize too early", 14, p.finalize(b))
	for {
		if v := read(b); time.Since(started) > 58*time.Second {
			_, err := n.send([]solStep{p.finalize(b), p.pay(b, u), p.pay(b, x), p.finalize(c), p.pay(c, u), p.pay(c, x)}, tk)
			var r *solRefused
			if err == nil {
				break
			} else if !errors.As(err, &r) || r.code != 14 || time.Since(started) > 100*time.Second {
				t.Fatalf("finalize: %v (%+v)", err, v)
			}
		}
		time.Sleep(time.Second)
	}
	for i := 0; read(b).Status != 2 || read(c).Status != 2; i++ {
		if i == 100 {
			t.Fatal("finalize wasn't confirmed")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("left after %.0f s", time.Since(started).Seconds())
	no("remove too early", 21, p.remove(b, u))
	// The user put in 5, 7 and 2 and gets 6, 6 and 2.
	if got, want := has(u), 100*sol-3*deposit; got != want {
		t.Fatalf("the user has %d lamports, wanted %d", got, want)
	}
	if got, want := has(x), uint64(100*sol); got != want {
		t.Fatalf("the exchange has %d lamports, wanted %d", got, want)
	}
}
