//go:build !js

package main

// Tests for "Try to rob it" (app_rob.go) and its page.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// robWant is what has to come of each try: how much more than its own share
// the exchange gets, whether the vault is closed after it, what Ann has then,
// who did something, and how many payments there were to look at.
var robWant = map[string]struct {
	took  int64
	over  bool
	ann   int64
	who   string
	txs   int
	quote string
}{
	"take":     {0, false, 90, "you net", 1, ""},
	"redirect": {0, false, 90, "you net", 1, ""},
	"guess":    {0, false, 90, "you net", 0, ""},
	"trade":    {0, false, 90, "ann you ann", 0, "The exchange offered a different split than agreed. Refusing."},
	"old":      {-10, true, 100, "you you ann", 3, ""},
	"asleep":   {-10, true, 100, "you you tower", 3, ""},
	"unseen":   {30, true, 60, "you you you", 3, ""},
	"vanish":   {-10, true, 100, "you ann ann", 2, ""},
}

func hundredths(sats int64) int64 { // fees left out
	if sats < 0 {
		return -hundredths(-sats)
	}
	return (sats + basics.Unit/200) / (basics.Unit / 100)
}

func tryToRob(t *testing.T, r *robbery, move string) *RobResult {
	t.Helper()
	if v := r.view(); hundredths(v.Ann) != 90 || hundredths(v.You) != 10 || v.Wait != 0 || !v.Vault {
		t.Fatalf("before %s the vault is shared as %+v", move, v)
	}
	res, err := r.rob(move)
	if err != nil {
		t.Fatalf("%s: %v", move, err)
	}
	want, who := robWant[move], []string{}
	last, all := int64(0), int64(robLocked)
	for _, s := range res.Steps {
		who = append(who, s.Who)
		if s.Block < last {
			t.Fatalf("%s goes back in time: %+v", move, res.Steps)
		}
		last = s.Block
		if sum := s.Ann + s.You + s.Wait; sum > all+10_000 || sum < all-10_000 {
			t.Fatalf("%s: %d of %d coins are accounted for after %q", move, sum, all, s.Text)
		}
	}
	end := res.Steps[len(res.Steps)-1]
	if hundredths(res.Took) != want.took || res.Over != want.over || hundredths(end.Ann) != want.ann || strings.Join(who, " ") != want.who || len(res.Txs) != want.txs || res.Quote != want.quote {
		t.Fatalf("%s came to %+v\nwant %+v", move, res, want)
	}
	if res.Head == "" || res.Why == "" {
		t.Fatalf("%s says nothing: %+v", move, res)
	}
	for _, x := range res.Txs {
		if refused := x.Said != ""; refused == want.over {
			t.Fatalf("%s: about %s the network said %q", move, x.What, x.Said)
		}
	}
	return res
}

// TestRob: every try, on the practice chain.
func TestRob(t *testing.T) {
	if len(robMoves) != len(robWant) {
		t.Fatalf("%d tries, %d of them tested", len(robMoves), len(robWant))
	}
	for move := range robWant {
		move := move
		t.Run(move, func(t *testing.T) {
			t.Parallel()
			r, err := newRobbery()
			if err != nil {
				t.Fatal(err)
			}
			res := tryToRob(t, r, move)
			t.Logf("%+d hundredths: %s. %s %s", hundredths(res.Took), res.Head, res.Quote, res.Why)
			for _, s := range res.Steps {
				t.Logf("  block %d, %s: %s", s.Block, s.Who, s.Text)
			}
		})
	}
	if _, err := robPage("nonsense"); err == nil {
		t.Fatal("it made a try nobody knows")
	}
}

// TestRobAgain: what failed leaves the vault as it was, for Ann too, and what
// closed it leads to a new one.
func TestRobAgain(t *testing.T) {
	r, err := newRobbery()
	if err != nil {
		t.Fatal(err)
	}
	for _, move := range []string{"trade", "take", "trade", "redirect", "trade", "guess", "take"} {
		tryToRob(t, r, move)
	}
	if err := r.w.Order("btc", "sell", robTrade); err != nil {
		t.Fatalf("after the failed tries Ann can't trade any more: %v", err)
	}
	if err := r.w.Order("btc", "buy", robTrade); err != nil {
		t.Fatal(err)
	}
	tryToRob(t, r, "old")

	defer func() { robNow.r = nil }()
	vault := func() *robbery { return robNow.r }
	if _, err := robPage(""); err != nil {
		t.Fatal(err)
	}
	first := vault()
	for i, c := range []struct {
		move string
		same bool
	}{{"take", true}, {"unseen", false}, {"", false}, {"vanish", false}, {"asleep", false}} {
		out, err := robPage(c.move)
		if err != nil {
			t.Fatal(err)
		}
		if hundredths(out.Before.Ann) != 90 || !out.Before.Vault || (out.Result == nil) != (c.move == "") {
			t.Fatalf("%d, %q: %+v", i, c.move, out)
		}
		if (vault() == first) != c.same {
			t.Fatalf("%d, %q: the same vault: %v", i, c.move, !c.same)
		}
	}
}

// TestRobOnBitcoin makes the same tries on a real Bitcoin node (btcd's private
// test chain), so the page tells what really happens there.
func TestRobOnBitcoin(t *testing.T) {
	for _, moves := range [][]string{{"take", "redirect", "trade", "old"}, {"asleep"}, {"unseen"}, {"vanish"}} {
		node := newNodeChain(t)
		r, err := newRobberyOn(node, node.e.Cfg, node.e.RPCAddr(), func(*nodes.ChainConn) {})
		if err != nil {
			t.Fatal(err)
		}
		for _, move := range moves {
			res := tryToRob(t, r, move)
			t.Logf("%s: %+d hundredths, %s", move, hundredths(res.Took), res.Head)
			for _, x := range res.Txs {
				if x.Said != "" {
					t.Logf("  %s: %s", x.What, x.Said)
				}
			}
		}
	}
}

// TestRobPage: the page and its parts are on the website, and only there. A
// link to it has a picture of its own.
func TestRobPage(t *testing.T) {
	a := &webApp{built: true, stamp: "abc"}
	h, err := a.handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "castle.example"
		r.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := get("/rob")
	page := w.Body.String()
	for _, want := range []string{"Rob this vault</h1>", `<script src="rob.js"></script>`, `castlekeep.wasm?v=abc"`, `wasm_exec.js?v=abc"`,
		`"og:url" content="https://castle.example/rob"`, `"og:image" content="https://castle.example/rob-link.png"`, "Nobody has audited it"} {
		if strings.Count(page, want) != 1 {
			t.Fatalf("the page has %q %d times", want, strings.Count(page, want))
		}
	}
	for move := range robMoves {
		if strings.Count(page, `data-move="`+move+`"`) != 1 {
			t.Fatalf("the page has no button for %q", move)
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	if w.Code != http.StatusOK || !strings.Contains(csp, "'wasm-unsafe-eval'") || !strings.Contains(csp, "connect-src 'self';") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("the page: %d, policy %q", w.Code, csp)
	}
	if w := get("/rob.js"); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(w.Body.String(), "castlekeepWallet.rob(") {
		t.Fatalf("its script: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w := get("/rob-link.png"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Fatalf("its picture: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if !strings.Contains(get("/").Body.String(), `href="rob"`) {
		t.Fatal("the front page doesn't lead to it")
	}
	a.built, a.stamp = false, ""
	if w := get("/rob"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("while the wallet is being built: %d, to %q", w.Code, w.Header().Get("Location"))
	}
}

// TestRobInBrowser presses every button on the page in a hidden browser. It
// must ask nobody anything, and leave nothing in the browser.
func TestRobInBrowser(t *testing.T) {
	var out struct {
		ID, First string
		Got       map[string]struct{ Chip, Head, Split string }
		Asked     []string
		Kept      int
		Wide      []int
		Errors    []string
	}
	inExtension(t, robSteps, &out)
	if out.First != "0.90 0.10 In the vault" {
		t.Fatalf("the page starts with %q", out.First)
	}
	chips := map[int64]string{0: "nothing", 30: "+0.30", -10: "−0.10"}
	splits := map[int64]string{90: "0.90 0.10 In the vault", 100: "1.00 0.00 Out of the vault", 60: "0.60 0.40 Out of the vault"}
	for move, want := range robWant {
		got := out.Got[move]
		t.Logf("%s: %s, %s (%s)", move, got.Chip, got.Head, got.Split)
		if got.Chip != chips[want.took] || got.Split != splits[want.ann] || got.Head == "" {
			t.Fatalf("%s came to %+v", move, got)
		}
	}
	switch {
	case len(out.Asked) > 0:
		t.Fatalf("during the tries the page asked for %q", out.Asked)
	case out.Kept != 0:
		t.Fatalf("it left %d things in the browser", out.Kept)
	case len(out.Wide) != 3 || out.Wide[0] > 0 || out.Wide[1] > 0 || out.Wide[2] > 0:
		t.Fatalf("on screens 1200, 375 and 320 wide it sticks out by %v", out.Wide)
	case len(out.Errors) > 0:
		t.Fatalf("errors in its page: %q", out.Errors)
	}
}

const robSteps = `
async function run(out) {
  await send("Target.createTarget", {url: server + "/rob"}); await sleep(300);
  const web = (await send("Target.getTargets")).targetInfos.find(t => t.type === "page" && t.url.startsWith(server));
  page = (await send("Target.attachToTarget", {targetId: web.targetId, flatten: true})).sessionId;
  await send("Runtime.enable", {}, page); await send("Log.enable", {}, page);
  await send("Emulation.setEmulatedMedia", {features: [{name: "prefers-reduced-motion", value: "reduce"}]}, page); // (tells the story without pauses)
  await until("document.querySelector('[data-move=take]') && !document.querySelector('[data-move=take]').disabled", "the vault to be ready");
  const split = () => ev("['ann', 'you', 'where'].map(id => document.getElementById(id).textContent).join(' ')");
  out.first = await split();
  await ev("performance.clearResourceTimings()");
  out.got = {};
  for (const move of ["take", "redirect", "guess", "trade", "old", "asleep", "unseen", "vanish"]) {
    await click("[data-move=" + move + "]");
    await until("!!document.querySelector('.end') && !document.querySelector('[data-move=take]').disabled", "what comes of " + move);
    const chip = await ev("(b => (b.classList.contains('go') ? b.closest('[data-try]').querySelector('h2') : b).querySelector('.got').textContent)(document.querySelector('[data-move=" + move + "]'))");
    out.got[move] = {chip, head: await ev("document.querySelector('.end h3').textContent"), split: await split()};
  }
  out.asked = await ev("performance.getEntriesByType('resource').map(r => r.name)");
  out.kept = await ev("localStorage.length");
  out.wide = [];
  for (const width of [1200, 375, 320]) {
    await send("Emulation.setDeviceMetricsOverride", {width, height: 800, deviceScaleFactor: 1, mobile: width < 700}, page); await sleep(200);
    out.wide.push(await ev("document.documentElement.scrollWidth - " + width));
  }
}
`
