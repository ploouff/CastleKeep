//go:build !js

package main

// go run . web: the browser wallet's page. It builds the wallet for the
// browser (GOOS=js GOARCH=wasm, app_browser_js.go) and serves the usual wallet
// page with web/boot.js added, which runs that wallet inside the page. A
// friend then needs only a link: the wallet, and its keys, live in their
// browser; the server never sees the keys.
//
// On a shared server (SERVER.md) it answers behind Caddy at the server's
// main address, and Caddy sends /chains, /exchange and /tower to the other
// programs. On this computer (without -shared) it passes those on itself, so
// the page has everything at one address (http://127.0.0.1:9500).
// Test networks only.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/web"
)

// bootJS runs the wallet in the page.
var bootJS = web.Page("boot.js")

// The browser wallet's files, in the web folder of the data folder.
const (
	wasmFile   = "castlekeep.wasm"
	loaderFile = "wasm_exec.js" // Go's loader for programs built for the browser
	stampFile  = "build.stamp"  // which sources the wasm was built from
)

// The website's front page and its pictures (app_front.go; the browser build,
// which serves no website, goes without).
var (
	withFront   = func(page string, _ *http.Request) string { return page }
	frontRoutes = func(*http.ServeMux) {}
)

func runWeb(args []string) {
	fl := flag.NewFlagSet("web", flag.ExitOnError)
	port := fl.Int("port", 9500, "port for the page")
	shared := fl.Bool("shared", false, "on a shared server behind Caddy (SERVER.md), which sends /chains, /exchange and /tower to the other programs itself")
	chains := fl.String("chains", "http://127.0.0.1:9100", "without -shared: the chains service, passed on at /chains")
	exch := fl.String("exchange", "http://127.0.0.1:9200", "without -shared: the exchange, passed on at /exchange")
	tower := fl.String("watchtower", "http://127.0.0.1:9400", "without -shared: the watchtower, passed on at /tower")
	data := fl.String("data", store.DataDir(), "folder for saved data; the built wallet goes in its web folder")
	src := fl.String("src", ".", "the console folder with Castlekeep's source, to build the browser wallet from")
	loader := fl.String("wasm-exec", "", "Go's wasm_exec.js, if it isn't in Go's own folder")
	noBrowser := fl.Bool("no-browser", false, "don't open the page in the browser")
	fl.Parse(args)

	app := &webApp{dir: filepath.Join(*data, "web")}
	ln, addr := listen(*port)
	fmt.Println("Castlekeep browser wallet (test networks only): the page, and the wallet built to run inside it.")
	fmt.Println("Each visitor's keys are made and kept in their own browser; this program never sees them.")
	go func() {
		err := webBuild(*src, app.dir, *loader, func(s string) { fmt.Println(s) })
		stamp, _ := os.ReadFile(filepath.Join(app.dir, stampFile))
		source, serr := sourceID(*src)
		app.mu.Lock()
		app.built, app.err = err == nil, err
		app.stamp, app.source = shortStamp(string(stamp)), source
		app.mu.Unlock()
		if err != nil {
			fmt.Println("Couldn't build the browser wallet:", err)
			return
		}
		fmt.Println("The browser wallet is ready.")
		ext, err := makeExtension(app.dir, source) // app_extension.go
		if err = errors.Join(serr, err); err != nil {
			fmt.Println("Couldn't pack the browser extension:", err)
		} else {
			app.mu.Lock()
			app.ext = ext
			app.mu.Unlock()
			fmt.Println("The browser extension is at /extension; its fingerprint is", ext.print)
		}
		if *shared {
			fmt.Println("Open your server's main address, e.g. https://castlekeep.example.com/ (Caddy sends it here).")
		} else {
			fmt.Println("Open:", addr)
			if !*noBrowser {
				openBrowser(addr)
			}
		}
	}()

	var pass map[string]string
	if !*shared {
		pass = map[string]string{"/chains": *chains, "/exchange": *exch, "/tower": *tower}
		fmt.Println("Passing /chains, /exchange and /tower on to", *chains+",", *exch, "and", *tower+", and /x/<name> to the other exchanges.")
	}
	h, err := app.handler(pass)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	// The wallet is a few MB: a slow connection gets ten minutes for it.
	srv := &http.Server{Handler: ownPagesOrExtension(*shared, h), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute,
		WriteTimeout: 10 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	fmt.Println("Page:", addr, "(it says so while the wallet is still being built)")
	srv.Serve(ln)
}

// handler serves the page, boot.js and the built wallet. pass maps a path
// (/chains, /exchange, /tower) to the program it is passed on to, for one
// address on this computer as Caddy gives on a server (nil: none).
func (a *webApp) handler(pass map[string]string) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.page)
	mux.HandleFunc("/boot.js", func(w http.ResponseWriter, r *http.Request) {
		door.ServeText(w, r, "text/javascript; charset=utf-8", bootJS) // door/pages.go
	})
	mux.HandleFunc("/version", versionHandler(a.version, a.sourceName)) // app_version.go
	frontRoutes(mux)
	paperRoutes(mux)              // app_papers.go
	mux.HandleFunc("/rob", a.rob) // app_rob_page.go
	mux.HandleFunc("/rob.js", func(w http.ResponseWriter, r *http.Request) {
		door.ServeText(w, r, "text/javascript; charset=utf-8", robJS)
	})
	mux.HandleFunc("/extension", a.extensionHelp)
	mux.HandleFunc("/extension.zip", a.extensionZip)
	mux.HandleFunc("/"+loaderFile, a.file(loaderFile, "text/javascript; charset=utf-8"))
	mux.HandleFunc("/"+wasmFile, a.file(wasmFile, "application/wasm"))
	for prefix, to := range pass {
		u, err := url.Parse(to)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("%s isn't a web address (for %s)", to, prefix)
		}
		mux.Handle(prefix+"/", http.StripPrefix(prefix, passOn(u)))
	}
	if chains, ok := pass["/chains"]; ok {
		mux.Handle("/evm/", evmPass(chains))
		mux.Handle("/x/", exchangePass(chains))
	}
	return securityHeaders(mux), nil
}

// evmPass passes /evm/<chain> on to that chain's test node on this computer.
// A page may only call its own address, and the private EVM test nodes don't
// say other pages may call them (the public test networks' nodes do, so the
// browser wallet calls those directly). The chains service says where each
// node is.
func evmPass(chains string) http.Handler {
	var (
		mu    sync.Mutex
		addrs map[string]string
		asked time.Time
	)
	node := func(id string) string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(asked) > 5*time.Second {
			var st []nodes.ChainStatus
			if door.CallAs("the chains", door.HttpClient, chains, "/chains", talk.Empty{}, &st) == nil {
				addrs, asked = map[string]string{}, time.Now()
				for _, c := range st {
					if c.Eth != nil && !c.Eth.Public {
						addrs[c.ID] = c.Eth.URL
					}
				}
			}
		}
		return addrs[id]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		to := node(strings.TrimPrefix(r.URL.Path, "/evm/"))
		u, err := url.Parse(to)
		if to == "" || err != nil || r.Method != http.MethodPost {
			http.Error(w, "No test node here for that chain.", http.StatusNotFound)
			return
		}
		p := &httputil.ReverseProxy{Director: func(q *http.Request) {
			q.URL.Scheme, q.URL.Host, q.URL.Path, q.URL.RawPath, q.Host = u.Scheme, u.Host, u.Path, u.RawPath, u.Host
			q.Header.Del("Origin") // this program checked where it came from (door/pages.go)
			q.Header.Del("Sec-Fetch-Site")
		}}
		p.ServeHTTP(w, r)
	})
}

// exchangePass passes /x/<name>/... on to the exchange of that name on this
// computer (exchange/list.go). The chains service says where it is.
func exchangePass(chains string) http.Handler {
	var (
		mu    sync.Mutex
		list  []talk.ExchangeEntry
		asked time.Time
	)
	find := func(path string) string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(asked) > 5*time.Second {
			var l []talk.ExchangeEntry
			if door.CallAs("the chains", door.HttpClient, chains, "/exchanges", talk.Empty{}, &l) == nil {
				list, asked = l, time.Now()
			}
		}
		for _, e := range list {
			if e.Path != exchange.FirstPath && strings.HasPrefix(path, e.Path+"/") {
				return e.Path + " " + e.URL
			}
		}
		return ""
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix, to, _ := strings.Cut(find(r.URL.Path), " ")
		u, err := url.Parse(to)
		if err != nil || u.Host == "" {
			door.WriteErr(w, http.StatusBadGateway, "That exchange isn't running.")
			return
		}
		http.StripPrefix(prefix, passOn(u)).ServeHTTP(w, r)
	})
}

type webApp struct {
	dir    string
	mu     sync.Mutex
	built  bool
	err    error
	stamp  string     // what the wallet was built from (sourceStamp), for /version; app_version.go
	source string     // the same whichever Go built it (sourceID), for the extension
	ext    *extension // app_extension.go
}

// page is the usual wallet page with boot.js added, which loads the wallet
// into it. Until the wallet is built it says so (and reloads by itself).
func (a *webApp) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	a.mu.Lock()
	built, err := a.built, a.err
	a.mu.Unlock()
	if !built {
		msg := "The wallet is being prepared on the server. That takes a minute or two after an update; this page reloads by itself."
		refresh := `<meta http-equiv="refresh" content="10">`
		if err != nil {
			msg, refresh = "The wallet couldn't be prepared on the server. Whoever runs it can see why in the web program's output.", ""
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">%s<title>Castlekeep</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:34em;margin:4em auto;padding:0 1em;color:#17212B;background:#E8ECF0}@media(prefers-color-scheme:dark){body{color:#DCE3EA;background:#12181E}}</style></head>
<body><h1>Castlekeep</h1><p>%s</p><p>Test networks only: the coins have no value.</p></body></html>`, refresh, msg)
		return
	}
	v := a.version()
	door.ServePage(w, r, withFront(withVersion(web.Page("index.html"), v, a.preload(v)+"\n<script src=\"boot.js\"></script>"), r)) // door/pages.go, app_front.go, app_version.go
}

// preload has the browser start getting the wallet's program along with a page.
func (a *webApp) preload(v string) string {
	return fmt.Sprintf(`
<link rel="preload" href="%s?v=%s" as="fetch" type="application/wasm" crossorigin>
<link rel="preload" href="%s?v=%s" as="script">`, wasmFile, v, loaderFile, v)
}

// version is the build stamp of the wallet being served, "" until it is built.
func (a *webApp) version() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.built {
		return ""
	}
	return a.stamp
}

// sourceName is sourceID of the wallet being served.
func (a *webApp) sourceName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.source
}

// file serves one of the built files, compressed if the browser takes that.
func (a *webApp) file(name, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		built := a.built
		a.mu.Unlock()
		if !built {
			http.Error(w, "The wallet is still being prepared.", http.StatusServiceUnavailable)
			return
		}
		path := filepath.Join(a.dir, name)
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			if _, err := os.Stat(path + ".gz"); err == nil {
				path += ".gz"
				w.Header().Set("Content-Encoding", "gzip")
			}
		}
		f, err := os.Open(path)
		if err != nil {
			http.Error(w, "Not built yet.", http.StatusServiceUnavailable)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "no-cache") // ask again each visit; unchanged files answer 304
		if v := a.version(); v != "" && r.URL.Query().Get("v") == v {
			// Asked for by its version: the browser needn't ask for this one again.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("Vary", "Accept-Encoding")
		http.ServeContent(w, r, name, info.ModTime(), f)
	}
}

// passOn hands requests on to another program on this computer. Its answers
// come without the headers that securityHeaders adds to them: a browser that
// finds one twice may take neither.
func passOn(u *url.URL) http.Handler {
	p := httputil.NewSingleHostReverseProxy(u)
	p.ModifyResponse = func(r *http.Response) error {
		twice := http.Header{}
		door.PageHeaders(twice, r.Request)
		for k := range twice {
			r.Header.Del(k)
		}
		return nil
	}
	return p
}

// securityHeaders: the page holds keys, so it mustn't be framed by another
// site or sniffed as another type.
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		door.PageHeaders(w.Header(), r)
		h.ServeHTTP(w, r)
	})
}

// ------------------------------------------------------------------ building

// webBuild builds the browser wallet into dir from the sources in src,
// unless it is already built from these same sources with this same Go:
// castlekeep.wasm (and a compressed copy) and Go's loader for it.
func webBuild(src, dir, loader string, say func(string)) error {
	if b, err := os.ReadFile(filepath.Join(src, "go.mod")); err != nil || !strings.Contains(string(b), "module castlekeep-console") {
		return fmt.Errorf("%s isn't Castlekeep's console folder (no go.mod for castlekeep-console): start this in that folder, or give -src", src)
	}
	goCmd := goTool()
	version, err := exec.Command(goCmd, "env", "GOVERSION").Output()
	if err != nil {
		return fmt.Errorf("couldn't run Go (%s): %v", goCmd, err)
	}
	stamp, err := sourceStamp(src, strings.TrimSpace(string(version)))
	if err != nil {
		return err
	}
	if b, err := os.ReadFile(filepath.Join(dir, stampFile)); err == nil && string(b) == stamp && allExist(dir, wasmFile, wasmFile+".gz", loaderFile) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	say("Building the browser wallet with " + strings.TrimSpace(string(version)) + " (a minute or two the first time)…")
	tmp := filepath.Join(dir, wasmFile+".tmp")
	overlay, mod, clean, err := webSources(src)
	if err != nil {
		return err
	}
	defer clean()
	build := func(more ...string) error {
		args := append([]string{"build", "-trimpath", "-buildvcs=false", "-overlay", overlay, "-ldflags=-s -w -buildid=", "-o", tmp}, more...)
		cmd := exec.Command(goCmd, append(args, ".")...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build failed: %v\n%s", err, out)
		}
		return nil
	}
	if mod != "" {
		if err = build("-modfile", mod); err != nil {
			say("This Go can't leave out the signing library's table, so the wallet is a bit bigger. (" + err.Error() + ")")
			mod = ""
		}
	}
	if mod == "" {
		err = build()
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if loader == "" {
		if loader, err = findLoader(goCmd); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := copyFile(loader, filepath.Join(dir, loaderFile)); err != nil {
		return err
	}
	if err := gzipFile(tmp, filepath.Join(dir, wasmFile+".gz")); err != nil {
		return err
	}
	if err := gzipFile(filepath.Join(dir, loaderFile), filepath.Join(dir, loaderFile+".gz")); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, wasmFile)); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, stampFile), []byte(stamp), 0o644)
}

// webSources lists what the build reads instead of what's in src: for go build
// -overlay, and a go.mod for -modfile ("" = the usual one). It lets the build
// read the embedded contracts with Linux's line endings also when this copy of
// the source has Windows' (git gives it those there): the wallet then comes out
// the same, byte for byte, everywhere (app_extension.go). And it leaves out what
// a browser can do without.
func webSources(src string) (list, mod string, clean func(), err error) {
	tmp, err := os.MkdirTemp("", "castlekeep-build-")
	if err != nil {
		return "", "", nil, err
	}
	undo := func() { os.RemoveAll(tmp) }
	clean = undo
	defer func() {
		if err != nil {
			undo()
		}
	}()
	use := map[string]string{}
	files, err := os.ReadDir(filepath.Join(src, "contract")) // (the pages stay out of the wallet: web/none_js.go)
	if err != nil {
		return "", "", nil, err
	}
	for _, f := range files {
		if f.IsDir() {
			continue
		}
		at, err := filepath.Abs(filepath.Join(src, "contract", f.Name()))
		if err != nil {
			return "", "", nil, err
		}
		b, err := os.ReadFile(at)
		if err != nil {
			return "", "", nil, err
		}
		if u := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")); len(u) != len(b) && !bytes.Contains(b, []byte{0}) {
			use[at] = filepath.Join(tmp, "contract-"+f.Name())
			if err := os.WriteFile(use[at], u, 0o644); err != nil {
				return "", "", nil, err
			}
		}
	}
	if mod, err = leaveOut(src, tmp, use); err != nil {
		return "", "", nil, err
	}
	b, err := json.Marshal(map[string]any{"Replace": use})
	if err != nil {
		return "", "", nil, err
	}
	list = filepath.Join(tmp, "overlay.json")
	return list, mod, clean, os.WriteFile(list, b, 0o644)
}

// leaveOut has the build use a copy of the signing library without its big
// table: the wallet works that out itself (nodes/btc_points.go). The copy is in
// dir, and for the build (use, its -overlay) it's a folder in src, so that it
// has the same name everywhere. It answers the go.mod to build with; "" if
// the library can't be found or looks different (then the table stays in).
func leaveOut(src, dir string, use map[string]string) (string, error) {
	const lib, file = "github.com/decred/dcrd/dcrec/secp256k1/v4", "compressedbytepoints.go"
	run := func(args ...string) (string, error) {
		cmd := exec.Command(goTool(), args...)
		cmd.Dir = src
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	from, err := run("list", "-m", "-f", "{{.Dir}}", lib)
	if err == nil && from == "" { // it isn't on this computer yet
		if _, err = run("mod", "download"); err == nil {
			from, err = run("list", "-m", "-f", "{{.Dir}}", lib)
		}
	}
	if b, no := os.ReadFile(filepath.Join(from, file)); err != nil || no != nil || !strings.Contains(string(b), "var compressedBytePoints = \"") {
		return "", nil
	}
	const folder = "secp256k1-small"
	src, err = filepath.Abs(src)
	if err != nil {
		return "", err
	}
	err = filepath.WalkDir(from, func(path string, f fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if f.IsDir() {
			return os.MkdirAll(filepath.Join(dir, folder, rel), 0o755)
		}
		if strings.HasSuffix(rel, "_test.go") || rel != "go.mod" && !strings.HasSuffix(rel, ".go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if rel == file {
			b = []byte("package secp256k1\n\nvar compressedBytePoints = \"\"\n")
		}
		at := filepath.Join(dir, folder, rel)
		use[filepath.Join(src, folder, rel)] = at
		return os.WriteFile(at, b, 0o644)
	})
	if err != nil {
		return "", err
	}
	mod, err := os.ReadFile(filepath.Join(src, "go.mod"))
	if err != nil {
		return "", err
	}
	sum, err := os.ReadFile(filepath.Join(src, "go.sum"))
	if err != nil {
		return "", err
	}
	mod = append(mod, fmt.Sprintf("\nreplace %s => ./%s\n", lib, folder)...)
	at := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(at, mod, 0o644); err != nil {
		return "", err
	}
	return at, os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o644)
}

// goTool is the go command: the one this program was built with (a server can
// have a newer Go beside the usual one, update.sh), or the one on the PATH.
func goTool() string {
	if p := filepath.Join(runtime.GOROOT(), "bin", basics.Exe("go")); runtime.GOROOT() != "" && allExist(filepath.Dir(p), filepath.Base(p)) {
		return p
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	return "go"
}

// findLoader finds wasm_exec.js in Go's own folder. It has to come from the
// same Go that built the wallet.
func findLoader(goCmd string) (string, error) {
	out, err := exec.Command(goCmd, "env", "GOROOT").Output()
	if err != nil {
		return "", fmt.Errorf("couldn't ask Go where it is: %v", err)
	}
	root := strings.TrimSpace(string(out))
	roots := []string{root}
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		roots = append(roots, real)
	}
	// Ubuntu's Go keeps some of its files under /usr/share instead of /usr/lib.
	if strings.HasPrefix(root, "/usr/lib/") {
		roots = append(roots, "/usr/share/"+strings.TrimPrefix(root, "/usr/lib/"))
	}
	var tried []string
	for _, r := range roots {
		for _, p := range []string{"lib/wasm/wasm_exec.js", "misc/wasm/wasm_exec.js"} {
			f := filepath.Join(r, filepath.FromSlash(p))
			if _, err := os.Stat(f); err == nil {
				return f, nil
			}
			tried = append(tried, f)
		}
	}
	return "", fmt.Errorf("couldn't find Go's wasm_exec.js (looked at %s). Point -wasm-exec at it, or install Go from go.dev/dl", strings.Join(tried, ", "))
}

// sourceFolders are the folders with what the programs are made of, next to the
// main one (MAP.md says what's in each).
var sourceFolders = []string{"basics", "talk", "store", "door", "nodes", "rules", "demo", "health", "watchtower", "exchange", "wallet", "contract", "nethttp", "web"}

// sourceStamp names the sources the wallet is built from (every file the
// build reads: Go files, go.mod and go.sum, and the embedded web pages and
// contract) and the Go that builds it.
func sourceStamp(src, goVersion string) (string, error) {
	var files []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && !slices.Contains(sourceFolders, rel) && !strings.HasPrefix(rel, "web/") {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(rel, "_test.go"):
		case strings.HasSuffix(rel, ".go"), rel == "go.mod", rel == "go.sum",
			strings.HasPrefix(rel, "web/"), strings.HasPrefix(rel, "contract/") && !strings.HasSuffix(rel, ".sol") && !strings.HasSuffix(rel, ".js"):
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	io.WriteString(h, goVersion+"\n")
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(f)))
		if err != nil {
			return "", err
		}
		if goVersion == "" {
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		}
		fmt.Fprintf(h, "%s %d\n", f, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sourceID names the sources alone: the same with another Go, and with Windows'
// or Linux's line endings. An extension compares it with its server's.
func sourceID(src string) (string, error) {
	s, err := sourceStamp(src, "")
	return shortStamp(s), err
}

func allExist(dir string, names ...string) bool {
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			return false
		}
	}
	return true
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o644)
}

func gzipFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(out, gzip.BestCompression)
	_, err = io.Copy(zw, in)
	err = errors.Join(err, zw.Close(), out.Close())
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, to)
}
