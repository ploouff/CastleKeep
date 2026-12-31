//go:build !js

package main

// The browser extension: the browser wallet (app_web.go), kept on the user's
// own computer.
//
// The wallet page at a server's address is sent again at every visit. Its keys
// stay in the browser, but the page's code can use them, so whoever controls
// the server could send a page that gives them away. The extension is the same
// page and the same wallet program as files on this computer: the server sends
// it no code, only the answers the wallet checks anyway. What it doesn't
// change: the extension itself has to come from somewhere. Its files are built
// the same, byte for byte, from the same sources with the same Go, so its
// fingerprint can be compared with someone else's.
//
//   - go run . extension builds it into the extension folder of the data
//     folder, ready for "Load unpacked" in Chrome, Edge or Brave.
//   - go run . web gives it out at /extension, with the steps.
//
// It works as in web/extension.js (which server) and web/boot.js (the start
// screen). The button in the browser's toolbar opens a small window
// (web/extension-small.html): balances, prices, buying, selling, sending and
// receiving. The wallet doesn't run in that window, which closes at every click
// beside it, but in a hidden page of the extension (web/extension-keeper.js),
// or in the full page while that's open. Test networks only.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/store"
)

var (
	//go:embed web/extension.js
	extensionJS string
	//go:embed web/extension-button.js
	extensionButtonJS string
	//go:embed web/extension-keeper.js
	extensionKeeperJS string
	//go:embed web/extension-small.html
	extensionSmallHTML string
	//go:embed web/extension-small.js
	extensionSmallJS string
)

const (
	extensionVersion = "1.6.0"
	extensionZip     = "castlekeep-extension.zip"

	// extensionKey is a public key that only gives the extension its name to
	// the browser (extensionID). Without one the browser makes a name from the
	// folder it's in, and in another folder its wallets would seem gone.
	extensionKey = "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAm1wJyV7D8weghNxSnRhPChpZr/8HDEhmfYuWWaTVAE19iclmbjoF86+ATpZr/EdMln8J/Da3BUJSiCYBvboW6OiIbUVnw8zlzGQ20uVVPZ+SlTHaCyX62TQeYTFsInpCdF8hcijgtf1TowZ6ULS53xHdgRgdcvwa48uWDAzIEVj5difyHlChKZOKlKBsVdEn5oA2KGqnuqQgvZV7QsQHr+3hEwqrkOZFfsoEE82VoZQA483XkzRIUYDcjGHfHpP2NCZkC9HTVsPGnAu2UZv9xSePspKyQxJ99KMSFoZ6QkJTBvxgC54NEjtZ2KGHkT9XrZEfu2BGoeOJvGI/ntTcFwIDAQAB"
)

// extensionID is the name browsers give the extension: letters a to p for the
// first 16 bytes of the key's hash.
func extensionID() string {
	der, _ := base64.StdEncoding.DecodeString(extensionKey)
	h := sha256.Sum256(der)
	var b strings.Builder
	for _, c := range h[:16] {
		b.WriteByte('a' + c>>4)
		b.WriteByte('a' + c&15)
	}
	return b.String()
}

// extensionOrigin is where its requests say they come from. Only the browser
// can say that, not a website.
func extensionOrigin() string { return "chrome-extension://" + extensionID() }

// extensionManifest tells the browser what the extension may do: talk to
// servers the user allows, one by one, have a hidden page of its own for the
// wallet ("offscreen"), and tell the user when an order fills or a price alert
// goes off, also with its pages closed ("notifications", "alarms", "storage").
// No access to other pages, and no page can reach into it.
func extensionManifest(source string) ([]byte, error) {
	icons := map[string]string{}
	for _, n := range extensionIcons {
		icons[fmt.Sprint(n)] = fmt.Sprintf("icon-%d.png", n)
	}
	return json.MarshalIndent(map[string]any{
		"manifest_version":       3,
		"name":                   "Castlekeep (test networks only)",
		"short_name":             "Castlekeep",
		"description":            "The Castlekeep wallet, kept on your own computer. Test networks only: the coins have no value.",
		"version":                extensionVersion,
		"version_name":           extensionVersion + " (" + source + ")",
		"key":                    extensionKey,
		"minimum_chrome_version": "116",
		"icons":                  icons,
		"action":                 map[string]any{"default_title": "Castlekeep", "default_icon": icons, "default_popup": "small.html"},
		"permissions":            []string{"alarms", "notifications", "offscreen", "storage"},
		"background":             map[string]any{"service_worker": "button.js"},
		// Asked for one server at a time, once it's chosen (web/extension.js).
		"optional_host_permissions": []string{"https://*/*", "http://127.0.0.1/*", "http://localhost/*"},
		"content_security_policy": map[string]any{"extension_pages": "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; " +
			"connect-src 'self' https: http://127.0.0.1:* http://localhost:*; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
			"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"},
	}, "", "  ")
}

// extensionPage is the wallet page with its scripts taken out into files (an
// extension's page may not have any inside), and the extension's own added.
func extensionPage(source string) (page string, scripts map[string]string) {
	b, _ := webFS.ReadFile("web/index.html")
	page, scripts = strings.ReplaceAll(string(b), "\r\n", "\n"), map[string]string{}
	for _, s := range door.InlineScripts(page) {
		name := fmt.Sprintf("page-%d.js", len(scripts)+1)
		scripts[name] = s
		page = strings.Replace(page, "<script>"+s+"</script>", `<script src="`+name+`"></script>`, 1)
	}
	return withVersion(page, source, "\n<script src=\"extension.js\"></script>\n<script src=\"boot.js\"></script>"), scripts
}

var pageColours = regexp.MustCompile(`(?ms)^:root(\[data-theme=dark\])?\{.*?^\}\n`)

// extensionSmall is the small window's page, in the wallet page's colours.
func extensionSmall(source string) string {
	b, _ := webFS.ReadFile("web/index.html")
	colours := pageColours.FindAllString(strings.ReplaceAll(string(b), "\r\n", "\n"), -1)
	page := strings.Replace(strings.ReplaceAll(extensionSmallHTML, "\r\n", "\n"), "/*COLOURS*/\n", strings.Join(colours, ""), 1)
	return withVersion(page, source, "")
}

// extensionKeeper is the hidden page the wallet runs in while only the small
// window is used.
const extensionKeeper = `<!doctype html>
<meta charset="utf-8">
<title>Castlekeep</title>
<script src="extension.js"></script>
<script src="keeper.js"></script>
`

const extensionReadme = `Castlekeep browser extension (test networks only: the coins have no value)

To add it to Chrome, Edge or Brave:
  1. Put this folder somewhere it can stay. The browser reads it from here.
  2. Open the browser's extensions page: type chrome://extensions in the address
     bar (edge://extensions in Edge).
  3. Turn on "Developer mode".
  4. Press "Load unpacked" and pick this folder.
  5. A page opens: type your server's address and allow it.

Press the Castlekeep button in the toolbar for the small window. If you don't
see it, press the puzzle piece and then the pin beside Castlekeep.

It tells you when an order fills or a price alert goes off, also while
Castlekeep is closed, as long as the browser is running. Settings has a switch.

To update it: put the new files in this same folder, over the old ones, then
press the round arrow at Castlekeep on the extensions page. Your wallets stay.
Removing the extension first would remove them.

Before you remove the extension: sign out of your account in it, or download a
backup of your wallet. Removing it removes the wallets kept in it.

LICENCES.txt has the licences of the other people's code inside.
`

// extensionFiles are the extension's files. dir has the wallet built by
// webBuild; source names what it was built from (sourceID).
func extensionFiles(dir, source string) (map[string][]byte, error) {
	manifest, err := extensionManifest(source)
	if err != nil {
		return nil, err
	}
	page, scripts := extensionPage(source)
	unix := func(s string) []byte { return []byte(strings.ReplaceAll(s, "\r\n", "\n")) }
	files := map[string][]byte{
		"manifest.json": append(manifest, '\n'),
		"index.html":    []byte(page),
		"extension.js":  unix(extensionJS),
		"button.js":     unix(extensionButtonJS),
		"small.html":    []byte(extensionSmall(source)),
		"small.js":      unix(extensionSmallJS),
		"keeper.html":   []byte(extensionKeeper),
		"keeper.js":     unix(extensionKeeperJS),
		"boot.js":       unix(bootJS),
		"README.txt":    []byte(strings.ReplaceAll(extensionReadme, "\n", "\r\n")),
		"LICENCES.txt":  []byte(strings.ReplaceAll(paper("licences.txt"), "\n", "\r\n")), // app_papers.go
	}
	for name, s := range scripts {
		files[name] = []byte(s)
	}
	for _, n := range extensionIcons {
		files[fmt.Sprintf("icon-%d.png", n)] = extensionIcon(n)
	}
	for _, name := range []string{wasmFile, loaderFile} {
		if files[name], err = os.ReadFile(filepath.Join(dir, name)); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// zipFiles packs files the same way every time.
func zipFiles(files map[string][]byte) ([]byte, error) {
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, n := range names {
		w, err := z.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Deflate, Modified: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[n]); err != nil {
			return nil, err
		}
	}
	err := z.Close()
	return out.Bytes(), err
}

// fingerprint is a file's SHA-256, as certutil and sha256sum print it.
func fingerprint(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var extensionIcons = []int{16, 32, 48, 128}

// extensionIcon draws the page's icon (index.html's rel=icon) n pixels wide:
// a vault door.
func extensionIcon(n int) []byte {
	green, paper := color.NRGBA{0x2D, 0x5D, 0x4C, 255}, color.NRGBA{0xE8, 0xEC, 0xF0, 255}
	at := func(x, y float64) (color.NRGBA, bool) { // on the icon's 32 x 32 drawing
		dx, dy := max(7-x, x-25, 0), max(9-y, y-23, 0)
		if dx*dx+dy*dy > 25 {
			return color.NRGBA{}, false
		}
		r := (x-16)*(x-16) + (y-16)*(y-16)
		if r < 5.5*5.5 && r > 2.5*2.5 {
			return paper, true
		}
		return green, true
	}
	const fine = 4
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for py := 0; py < n; py++ {
		for px := 0; px < n; px++ {
			var r, g, b, on int
			for i := 0; i < fine*fine; i++ {
				x := (float64(px) + (float64(i%fine)+.5)/fine) * 32 / float64(n)
				y := (float64(py) + (float64(i/fine)+.5)/fine) * 32 / float64(n)
				if c, ok := at(x, y); ok {
					r, g, b, on = r+int(c.R), g+int(c.G), b+int(c.B), on+1
				}
			}
			if on > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / on), uint8(g / on), uint8(b / on), uint8(on * 255 / (fine * fine))})
			}
		}
	}
	var out bytes.Buffer
	png.Encode(&out, img)
	return out.Bytes()
}

// ------------------------------------------------------------ go run . extension

func runExtension(args []string) {
	fl := flag.NewFlagSet("extension", flag.ExitOnError)
	data := fl.String("data", store.DataDir(), "folder for saved data; the extension goes in its extension folder")
	out := fl.String("out", "", "folder for the extension's files, instead of the one in -data")
	src := fl.String("src", ".", "the console folder with Castlekeep's source")
	loader := fl.String("wasm-exec", "", "Go's wasm_exec.js, if it isn't in Go's own folder")
	fl.Parse(args)
	if *out == "" {
		*out = filepath.Join(*data, "extension")
	}
	fmt.Println("Castlekeep browser extension (test networks only).")
	print, err := buildExtension(*src, filepath.Join(*data, "web"), *out, *loader, func(s string) { fmt.Println(s) })
	if err != nil {
		fmt.Println("Couldn't build the extension:", err)
		os.Exit(1)
	}
	fmt.Println("It's in this folder:", *out)
	fmt.Println()
	fmt.Println("To add it to Chrome, Edge or Brave:")
	fmt.Println("  1. Type chrome://extensions in the address bar (edge://extensions in Edge).")
	fmt.Println(`  2. Turn on "Developer mode".`)
	fmt.Println(`  3. Press "Load unpacked" and pick the folder above.`)
	fmt.Println("  4. A page opens: type your server's address and allow it.")
	fmt.Println("The Castlekeep button in the toolbar (under the puzzle piece, where you can pin it) opens the small window.")
	fmt.Println(`If it's already there, press the round arrow at Castlekeep on that page instead.`)
	fmt.Println()
	fmt.Println("To give it to a friend: " + zipBeside(*out))
	fmt.Println("Its fingerprint (SHA-256), the same for everyone who builds it from the same source with the same Go:")
	fmt.Println("  " + print)
}

// zipBeside is where the zip goes: beside the folder, which has only the extension's files.
func zipBeside(out string) string { return filepath.Join(filepath.Dir(out), extensionZip) }

// buildExtension builds the wallet (into web, unless it's there) and the
// extension's folder and zip, and answers the zip's fingerprint.
func buildExtension(src, web, out, loader string, say func(string)) (string, error) {
	if old, err := os.ReadDir(out); err == nil && len(old) > 0 {
		b, err := os.ReadFile(filepath.Join(out, "manifest.json"))
		if err != nil || !strings.Contains(string(b), extensionKey) {
			return "", fmt.Errorf("%s has other files in it: pick an empty folder with -out", out)
		}
	}
	if err := webBuild(src, web, loader, say); err != nil {
		return "", err
	}
	id, err := sourceID(src)
	if err != nil {
		return "", err
	}
	files, err := extensionFiles(web, id)
	if err != nil {
		return "", err
	}
	z, err := zipFiles(files)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	for name, b := range files {
		err = errors.Join(err, os.WriteFile(filepath.Join(out, name), b, 0o644))
	}
	if err = errors.Join(err, os.WriteFile(zipBeside(out), z, 0o644)); err != nil {
		return "", err
	}
	return fingerprint(z), nil
}

// ------------------------------------------------------------ from the server

// extension is what the web program gives out once the wallet is built.
type extension struct {
	zip   []byte
	print string
}

// makeExtension builds the zip that /extension.zip gives out.
func makeExtension(dir, source string) (*extension, error) {
	files, err := extensionFiles(dir, source)
	if err != nil {
		return nil, err
	}
	z, err := zipFiles(files)
	if err != nil {
		return nil, err
	}
	return &extension{z, fingerprint(z)}, nil
}

func (a *webApp) extension() *extension {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ext
}

func (a *webApp) extensionZip(w http.ResponseWriter, r *http.Request) {
	e := a.extension()
	if e == nil {
		http.Error(w, "The extension is still being prepared.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+extensionZip+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(e.zip)
}

func (a *webApp) extensionHelp(w http.ResponseWriter, r *http.Request) {
	e, get := a.extension(), "<p>The extension is still being prepared. Reload this page in a minute.</p>"
	if e != nil {
		get = fmt.Sprintf(`<p><a class="btn" href="extension.zip" download>Download the extension</a> <span class="s">%.1f MB</span></p>
<p class="s">Its fingerprint (SHA-256): <code>%s</code><br>Anyone who builds it from the same source with the same Go gets the same one: <code>go run . extension</code>. On Windows, <code>certutil -hashfile %s SHA256</code> shows a file's.</p>`,
			float64(len(e.zip))/1e6, html.EscapeString(e.print), extensionZip)
	}
	at := "this server's address"
	if serverName.MatchString(r.Host) { // (it's only shown, to whoever asked)
		at += " (<code>" + html.EscapeString(r.Host) + "</code>)"
	}
	door.ServePage(w, r, strings.NewReplacer("{{GET}}", get, "{{AT}}", at).Replace(extensionHelpPage))
}

var serverName = regexp.MustCompile(`^[a-zA-Z0-9.-]{1,100}(:[0-9]{1,5})?$`)

const extensionHelpPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Castlekeep browser extension</title>
<style>
body{font:16px/1.55 system-ui,sans-serif;max-width:42em;margin:3em auto;padding:0 1em;color:#17212B;background:#E8ECF0;overflow-wrap:break-word}
h1{font-size:28px;margin:0 0 .3em}h2{font-size:18px;margin:1.6em 0 .4em}li{margin:.35em 0}a{color:#1F5E8C}
.btn{display:inline-block;background:#2D5D4C;color:#fff;text-decoration:none;padding:10px 16px;border-radius:7px;font-weight:600}
.s{font-size:14px;color:#4B5A68}code{font:13px ui-monospace,Consolas,monospace;overflow-wrap:anywhere}
@media(prefers-color-scheme:dark){body{color:#DCE3EA;background:#12181E}.s{color:#9AA8B5}a{color:#8CC0EA}.btn{color:#fff}}
</style></head><body><main>
<h1>Castlekeep browser extension</h1>
<p>The wallet, kept on your own computer. A web page is sent again by the server at every visit, so whoever runs the server could change it. The extension's code changes only when you change it. Test networks only: the coins have no value.</p>
{{GET}}
<h2>Add it to Chrome, Edge or Brave on a computer</h2>
<ol>
<li>Unpack the download (on Windows: right-click it, Extract All) into a folder that can stay. The browser reads it from there.</li>
<li>Type <code>chrome://extensions</code> in the address bar (<code>edge://extensions</code> in Edge).</li>
<li>Turn on <b>Developer mode</b>.</li>
<li>Press <b>Load unpacked</b> and pick the folder.</li>
<li>A page opens. Type {{AT}} and allow it.</li>
</ol>
<p>The Castlekeep button in the toolbar opens a small window with your money, prices, buying, selling, swapping, sending and receiving. The extension also tells you when an order fills or a price alert goes off, as long as the browser is running. If you don't see the button, press the puzzle piece, then the pin beside Castlekeep.</p>
<h2>Bring your wallet</h2>
<p>With an account, sign in as usual. That signs you out here. From then on, type your password only in the extension. Without one, download a backup here and load it there, and don't use both copies.</p>
<h2>Update it</h2>
<p>Unpack the new download over the old folder, replacing the files in it. Then press the round arrow at Castlekeep on the extensions page. Your wallets stay. Don't remove the extension first: that would remove them.</p>
<h2>Before you remove it</h2>
<p>Sign out of your account in it, or download a backup. Removing the extension removes the wallets kept in it.</p>
<p><a href="./">Back to the wallet</a></p>
</main></body></html>`

// ------------------------------------------------------------ on this computer

// ownPagesAnd is OwnPages for the web program, which the extension may use as
// well: its requests go on as if from the program's own page, because the
// programs behind it only know that one.
func ownPagesAnd(origin string, h http.Handler) http.Handler {
	own := door.OwnPages(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") == origin && door.ThisComputer(r.Host) {
			r.Header.Del("Origin")
			r.Header.Del("Sec-Fetch-Site")
		}
		own.ServeHTTP(w, r)
	})
}
