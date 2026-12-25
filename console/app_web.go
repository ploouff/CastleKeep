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
	_ "embed"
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
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed web/boot.js
var bootJS string

// The browser wallet's files, in the web folder of the data folder.
const (
	wasmFile   = "castlekeep.wasm"
	loaderFile = "wasm_exec.js" // Go's loader for programs built for the browser
	stampFile  = "build.stamp"  // which sources the wasm was built from
)

// The website's front page and its pictures (app_front.go; the browser build,
// which serves no website, goes without).
var (
	withFront   = func(page string) string { return page }
	frontRoutes = func(*http.ServeMux) {}
)

func runWeb(args []string) {
	fl := flag.NewFlagSet("web", flag.ExitOnError)
	port := fl.Int("port", 9500, "port for the page")
	shared := fl.Bool("shared", false, "on a shared server behind Caddy (SERVER.md), which sends /chains, /exchange and /tower to the other programs itself")
	chains := fl.String("chains", "http://127.0.0.1:9100", "without -shared: the chains service, passed on at /chains")
	exch := fl.String("exchange", "http://127.0.0.1:9200", "without -shared: the exchange, passed on at /exchange")
	tower := fl.String("watchtower", "http://127.0.0.1:9400", "without -shared: the watchtower, passed on at /tower")
	data := fl.String("data", DataDir(), "folder for saved data; the built wallet goes in its web folder")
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
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		io.WriteString(w, bootJS)
	})
	mux.HandleFunc("/version", versionHandler(a.version, a.sourceName)) // app_version.go
	frontRoutes(mux)
	mux.HandleFunc("/extension", a.extensionHelp)
	mux.HandleFunc("/extension.zip", a.extensionZip)
	mux.HandleFunc("/"+loaderFile, a.file(loaderFile, "text/javascript; charset=utf-8"))
	mux.HandleFunc("/"+wasmFile, a.file(wasmFile, "application/wasm"))
	for prefix, to := range pass {
		u, err := url.Parse(to)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("%s isn't a web address (for %s)", to, prefix)
		}
		mux.Handle(prefix+"/", http.StripPrefix(prefix, httputil.NewSingleHostReverseProxy(u)))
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
		nodes map[string]string
		asked time.Time
	)
	node := func(id string) string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(asked) > 5*time.Second {
			var st []ChainStatus
			if callAs("the chains", httpClient, chains, "/chains", empty{}, &st) == nil {
				nodes, asked = map[string]string{}, time.Now()
				for _, c := range st {
					if c.Eth != nil && !c.Eth.Public {
						nodes[c.ID] = c.Eth.URL
					}
				}
			}
		}
		return nodes[id]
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
			q.Header.Del("Origin") // this program checked where it came from (app_own_pages.go)
			q.Header.Del("Sec-Fetch-Site")
		}}
		p.ServeHTTP(w, r)
	})
}

// exchangePass passes /x/<name>/... on to the exchange of that name on this
// computer (exchange_list.go). The chains service says where it is.
func exchangePass(chains string) http.Handler {
	var (
		mu    sync.Mutex
		list  []ExchangeEntry
		asked time.Time
	)
	find := func(path string) string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(asked) > 5*time.Second {
			var l []ExchangeEntry
			if callAs("the chains", httpClient, chains, "/exchanges", empty{}, &l) == nil {
				list, asked = l, time.Now()
			}
		}
		for _, e := range list {
			if e.Path != firstPath && strings.HasPrefix(path, e.Path+"/") {
				return e.Path + " " + e.URL
			}
		}
		return ""
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix, to, _ := strings.Cut(find(r.URL.Path), " ")
		u, err := url.Parse(to)
		if err != nil || u.Host == "" {
			writeErr(w, http.StatusBadGateway, "That exchange isn't running.")
			return
		}
		http.StripPrefix(prefix, httputil.NewSingleHostReverseProxy(u)).ServeHTTP(w, r)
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
	b, _ := webFS.ReadFile("web/index.html")
	servePage(w, withFront(withVersion(string(b), a.version(), "\n<script src=\"boot.js\"></script>"))) // app_own_pages.go, app_front.go, app_version.go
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
		w.Header().Set("Vary", "Accept-Encoding")
		http.ServeContent(w, r, name, info.ModTime(), f)
	}
}

// securityHeaders: the page holds keys, so it mustn't be framed by another
// site or sniffed as another type.
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pageHeaders(w.Header())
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
	overlay, clean, err := unixPages(src)
	if err != nil {
		return err
	}
	defer clean()
	cmd := exec.Command(goCmd, "build", "-trimpath", "-buildvcs=false", "-overlay", overlay, "-ldflags=-s -w -buildid=", "-o", tmp, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("go build failed: %v\n%s", err, out)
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

// unixPages lets the build read the embedded pages and contracts with Linux's
// line endings also when this copy of the source has Windows' (git gives it
// those there): the wallet then comes out the same, byte for byte, everywhere
// (app_extension.go). It answers a list for go build -overlay.
func unixPages(src string) (list string, clean func(), err error) {
	tmp, err := os.MkdirTemp("", "castlekeep-build-")
	if err != nil {
		return "", nil, err
	}
	clean = func() { os.RemoveAll(tmp) }
	defer func() {
		if err != nil {
			clean()
		}
	}()
	use := map[string]string{}
	for _, folder := range []string{"web", "contract"} {
		files, err := os.ReadDir(filepath.Join(src, folder))
		if err != nil {
			return "", nil, err
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			at, err := filepath.Abs(filepath.Join(src, folder, f.Name()))
			if err != nil {
				return "", nil, err
			}
			b, err := os.ReadFile(at)
			if err != nil {
				return "", nil, err
			}
			if u := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")); len(u) != len(b) && !bytes.Contains(b, []byte{0}) {
				use[at] = filepath.Join(tmp, folder+"-"+f.Name())
				if err := os.WriteFile(use[at], u, 0o644); err != nil {
					return "", nil, err
				}
			}
		}
	}
	b, err := json.Marshal(map[string]any{"Replace": use})
	if err != nil {
		return "", nil, err
	}
	list = filepath.Join(tmp, "overlay.json")
	return list, clean, os.WriteFile(list, b, 0o644)
}

// goTool is the go command: the one on the PATH, or the one this program was
// built with.
func goTool() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	if p := filepath.Join(runtime.GOROOT(), "bin", exe("go")); allExist(filepath.Dir(p), filepath.Base(p)) {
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
			if rel != "." && rel != "web" && rel != "contract" {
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
