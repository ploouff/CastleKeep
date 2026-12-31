//go:build !js

package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// TestFrontPage: the website has its front page and the pictures on it, light
// and dark; the extension and the wallet program's own page don't.
func TestFrontPage(t *testing.T) {
	a := &webApp{built: true, stamp: "x"}
	h, err := a.handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	page := get("/").Body.String()
	if strings.Count(page, `<template id="ckFront">`) != 1 || strings.Index(page, "ckFront") > strings.LastIndex(page, "</body>") || strings.Count(page, `name="description"`) != 1 {
		t.Fatal("the website's page is without its front page")
	}
	if !strings.Contains(page, "Test networks only: the coins have no value.") || !strings.Contains(page, "nobody has audited it") {
		t.Fatal("the front page doesn't say what Castlekeep is and isn't")
	}
	shots := regexp.MustCompile(`data-shot="(\w+)"`).FindAllStringSubmatch(page, -1)
	if len(shots) < 2 {
		t.Fatalf("the front page has %d pictures", len(shots))
	}
	for _, s := range shots {
		for _, look := range []string{"light", "dark"} {
			path := "/front-" + s[1] + "-" + look + ".webp"
			if w := get(path); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/webp" || !strings.HasPrefix(w.Body.String(), "RIFF") {
				t.Fatalf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
			}
		}
	}
	// A link to the site shows a picture, at the site's own address.
	for _, c := range []struct{ host, proto, want string }{
		{"castle.example", "https", "https://castle.example/front-link.png"},
		{"127.0.0.1:9500", "", "http://127.0.0.1:9500/front-link.png"},
		{"a\"><script>", "https", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = c.host
		r.Header.Set("X-Forwarded-Proto", c.proto)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		got := ""
		if m := regexp.MustCompile(`"og:image" content="([^"]*)"`).FindStringSubmatch(w.Body.String()); m != nil {
			got = m[1]
		}
		if got != c.want {
			t.Fatalf("at %s the picture of a link is %q, want %q", c.host, got, c.want)
		}
	}
	if w := get("/front-link.png"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Fatalf("the link's picture: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if p, _ := extensionPage("x"); strings.Contains(p, "ckFront") {
		t.Fatal("the extension carries the website's front page")
	}
	if b, _ := webFS.ReadFile("web/index.html"); strings.Contains(string(b), "ckFront") {
		t.Fatal("the front page is in the wallet's own page")
	}
}

// TestFrontPageInBrowser: only a new visitor gets the front page. Someone with
// a wallet here goes straight in, and to the sign-in box after signing out.
func TestFrontPageInBrowser(t *testing.T) {
	var out struct {
		ID, Prices, Pick, Up, Local, Again, Left string
		Pictures, Inert                          int
		Errors                                   []string
	}
	inExtension(t, frontSteps, &out)
	switch {
	case !regexp.MustCompile(`Bitcoin \$[\d,.]+`).MatchString(out.Prices):
		t.Fatalf("the prices on the front page: %q", out.Prices)
	case out.Pictures != 3:
		t.Fatalf("%d of its 3 pictures are there", out.Pictures)
	case out.Pick != "alone true":
		t.Fatalf("choosing how the vault opens: %q", out.Pick)
	case out.Up != "false bwUp":
		t.Fatalf("New account leads to %q", out.Up)
	case out.Local != "false open" || out.Inert != 0:
		t.Fatalf("trying it without an account leads to %q, with %d parts still switched off", out.Local, out.Inert)
	case out.Again != "false open":
		t.Fatalf("with a wallet here the site starts with %q", out.Again)
	case out.Left != "false bwIn":
		t.Fatalf("after signing out it shows %q", out.Left)
	case len(out.Errors) > 0:
		t.Fatalf("errors in its page: %q", out.Errors)
	}
}

const frontSteps = `
async function run(out) {
  await send("Target.createTarget", {url: server + "/"}); await sleep(300);
  const web = (await send("Target.getTargets")).targetInfos.find(t => t.type === "page" && t.url.startsWith(server));
  page = (await send("Target.attachToTarget", {targetId: web.targetId, flatten: true})).sessionId;
  await send("Runtime.enable", {}, page); await send("Log.enable", {}, page);
  const at = () => ev("!!document.getElementById('fpPage') + ' ' + (document.getElementById('bwShade') ? [...document.querySelectorAll('[data-bwpane]')].filter(p => !p.hidden).map(p => p.id || p.dataset.bwpane).join() : 'open')");
  await until("document.getElementById('fpPage') && !document.getElementById('fpPrices').hidden", "the front page and its prices");
  out.prices = await ev("document.getElementById('fpCoins').innerText.replace(/\\s+/g, ' ')");
  await ev("document.querySelectorAll('#fpPage img').forEach(i => { i.loading = 'eager'; })");
  await until("[...document.querySelectorAll('#fpPage img')].every(i => i.complete)", "its pictures");
  out.pictures = await ev("[...document.querySelectorAll('#fpPage img')].filter(i => i.naturalWidth > 0).length");
  await click("#fpPage button[data-now=alone]");
  out.pick = await ev("document.getElementById('fpDraw').dataset.now + ' ' + document.querySelector('#fpPage button[data-now=alone]').getAttribute('aria-checked')");
  await click("#fpPage [data-fp=up]"); out.up = await at(); out.inert = await ev("document.querySelectorAll('[inert]:has(#bwShade), #bwShade[inert]').length"); // (what's behind that box stays off until the wallet opens)
  await click("#bwAboutGo"); await click("#fpPage [data-fp=local]");
  await until("!!window.castlekeepWallet", "the wallet");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && !!localStorage.getItem('ck-notice')", "the wallet to open"); out.local = await at(); out.inert += await ev("document.querySelectorAll('[inert]').length");
  await send("Page.reload", {}, page); await sleep(500);
  await until(opened, "the wallet to open again"); out.again = await at();
  await click("#outBtn"); await click("#bwOutGo"); await sleep(500);
  await until("!!document.getElementById('bwShade') && !!window.castlekeepWallet", "the start screen"); out.left = await at();
}
`
