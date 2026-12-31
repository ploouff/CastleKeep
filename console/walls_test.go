//go:build !js

package main

// The walls between the parts, and MAP.md, which says where everything is.
// These tests read the sources and the map, and fail when the two don't agree:
// a part that uses one it shouldn't, something that's only done in one place
// done in another, a new way into the rules, a file the map doesn't have.

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

const ownCode = "castlekeep-console"

// mapTable reads the table under one of MAP.md's headings.
func mapTable(t *testing.T, heading string) (rows [][]string) {
	t.Helper()
	raw, err := os.ReadFile("MAP.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("MAP.md has no %q", heading)
	}
	rest, _, _ = strings.Cut(rest, "\n## ")
	for _, l := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(l, "| ") || strings.HasPrefix(l, "| --- ") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.ReplaceAll(l, `\|`, "\x00"), "| "), " | ")
		for i := range cells {
			cells[i] = strings.ReplaceAll(strings.TrimSpace(cells[i]), "\x00", "|")
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 {
		t.Fatalf("MAP.md: nothing under %q", heading)
	}
	return rows[1:] // (without the column names)
}

var ticked = regexp.MustCompile("`([^`\n]+)`")

// named are the words in `these` in a text.
func named(s string) (out []string) {
	for _, m := range ticked.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// TestWalls: a part uses the ones MAP.md says it may, and no others.
func TestWalls(t *testing.T) {
	uses := map[string]map[string]string{} // part -> what it uses -> where
	for _, file := range sourceFiles(t) {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		part := path.Dir(file)
		if uses[part] == nil {
			uses[part] = map[string]string{}
		}
		for _, i := range f.Imports {
			if other, ok := strings.CutPrefix(strings.Trim(i.Path.Value, `"`), ownCode+"/"); ok {
				uses[part][other] = file
			}
		}
	}
	lower := map[string]bool{"contract": true, "nethttp": true}
	for _, r := range mapTable(t, "The parts") {
		part := strings.Trim(r[0], "`")
		may := strings.Fields(strings.TrimPrefix(r[len(r)-1], "nothing"))
		if uses[part] == nil {
			t.Errorf("MAP.md has a part %s that isn't there", part)
		}
		for other, file := range uses[part] {
			if !slices.Contains(may, other) {
				t.Errorf("%s uses %s: MAP.md doesn't let the part %s do that", file, other, part)
			}
		}
		for _, other := range may {
			if uses[part][other] == "" {
				t.Errorf("MAP.md lets %s use %s, which it doesn't: take it off the list", part, other)
			}
			if !lower[other] {
				t.Errorf("MAP.md: %s uses %s, which comes after it", part, other)
			}
		}
		lower[part] = true
		delete(uses, part)
	}
	delete(uses, "contract")
	delete(uses, "nethttp")
	for part := range uses {
		t.Errorf("MAP.md doesn't have the part %s", part)
	}
	// Whatever else the table says one day: these three only know each other by
	// what comes over the line.
	for _, r := range mapTable(t, "The parts") {
		if part := strings.Trim(r[0], "`"); part != "." && regexp.MustCompile(`\b(exchange|wallet|watchtower|demo)\b`).MatchString(r[len(r)-1]) {
			t.Errorf("%s may not use %s", part, r[len(r)-1])
		}
	}
}

// onlyThere is what each row of "Only in one place" looks like in the code.
var onlyThere = map[string]string{
	"Checking a signature":                           `\.(Verify|VerifyASN1|ParseSignature|ParseDERSignature|RecoverCompact|NewEngine)\(`,
	"Signing with a vault's key":                     `txscript\.RawTxInTapscriptSignature|\becdsa\.Sign|musig2\.Sign\(|schnorr\.Sign\(key, h\)`,
	"Signing with an account's key":                  `schnorr\.Sign\(k, digest\)`,
	"Signing a payment out of a program's own coins": `txscript\.(TaprootWitnessSignature|WitnessSignature|RawTxInWitnessSignature)|SignCompact|ed25519\.Sign\(`,
	"Random secrets, locking, comparing secrets":     `"crypto/(rand|subtle|aes|cipher|hmac|des|rc4)"|"golang\.org/x/crypto/(scrypt|bcrypt|argon2|pbkdf2|chacha20poly1305)"`,
	"Moving cash":                                    `\bcashMove\(|\bcashSeq\[[^]]*\]\s*(\+\+|=)|\bCashSeq\[[^]]*\]\s*(\+\+|=)`,
	"Listening for requests":                         `net\.Listen\(|ListenAndServe|http\.Serve\(|http\.Server\{`,
	"Writing files":                                  `os\.(WriteFile|Create|CreateTemp|Rename|OpenFile|Truncate|Symlink|Link)\(`,
	"Starting other programs":                        `exec\.Command|syscall\.(Exec|ForkExec|StartProcess)\(|os\.StartProcess\(`,
	"Saying what a page may do":                      `Content-Security-Policy"|Strict-Transport-Security"|X-Frame-Options"`,
	"Reaching into Go's or the system's insides":     `"unsafe"|go:linkname`,
}

// everySigning are all ways of signing: each has to be in one of the rows, so a
// new one can't slip past the names above.
var everySigning = regexp.MustCompile(`\b(schnorr|ecdsa|secpecdsa|ed25519|musig2)\.Sign\w*\(|\btxscript\.\w*Signature\(`)

// TestMap: what MAP.md says is only done in some files is done nowhere else, and
// still there; and it has every file there is, and none that isn't.
func TestMap(t *testing.T) {
	files := append(sourceFiles(t), "nethttp/js.go", "nethttp/other.go")
	slices.Sort(files)
	files = slices.Compact(files)
	text := map[string][]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text[f] = strings.Split(string(raw), "\n")
	}
	signs := map[string]bool{} // "file:line" that a row about signing has
	rows := mapTable(t, "Only in one place")
	for _, r := range rows {
		pattern, ok := onlyThere[r[0]]
		if !ok {
			t.Errorf("nothing checks MAP.md's %q", r[0])
			continue
		}
		looks := regexp.MustCompile(pattern)
		var may []string
		for _, n := range named(r[1]) {
			if strings.HasSuffix(n, ".go") {
				may = append(may, n)
			}
		}
		seen := map[string]bool{}
		for f, lines := range text {
			for i, l := range lines {
				if strings.HasPrefix(strings.TrimSpace(l), "//") && !strings.HasPrefix(l, "//go:") || !looks.MatchString(l) {
					continue
				}
				seen[f] = true
				if strings.HasPrefix(r[0], "Signing") {
					signs[fmt.Sprintf("%s:%d", f, i+1)] = true
				}
				if !slices.Contains(may, f) {
					t.Errorf("%s:%d: %s. MAP.md says that's only done in %s:\n\t%s", f, i+1, r[0], strings.Join(may, ", "), strings.TrimSpace(l))
				}
			}
		}
		for _, f := range may {
			if !seen[f] {
				t.Errorf("MAP.md says %q is done in %s, but it isn't", r[0], f)
			}
		}
	}
	if len(rows) != len(onlyThere) {
		t.Errorf("MAP.md has %d things that are only in one place, and this test %d", len(rows), len(onlyThere))
	}
	for f, lines := range text {
		for i, l := range lines {
			if at := fmt.Sprintf("%s:%d", f, i+1); everySigning.MatchString(l) && !strings.HasPrefix(strings.TrimSpace(l), "//") && !signs[at] {
				t.Errorf("%s signs something, and MAP.md doesn't say what:\n\t%s", at, strings.TrimSpace(l))
			}
		}
	}

	// Every file.
	raw, err := os.ReadFile("MAP.md")
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, n := range named(string(raw)) {
		if has[n] = true; !strings.HasSuffix(n, ".go") && !(strings.HasPrefix(n, "web/") && path.Ext(n) != "" && !strings.Contains(n, "*")) {
			continue
		}
		if _, err := os.Stat(n); err != nil {
			t.Errorf("MAP.md names %s, which isn't there", n)
		}
	}
	pieces, _ := filepath.Glob("web/*/*")
	if len(pieces) < 70 {
		t.Errorf("found only %d pieces of the pages", len(pieces))
	}
	for _, f := range pieces {
		if f = filepath.ToSlash(f); !has[f] {
			t.Errorf("MAP.md doesn't say what %s is for", f)
		}
	}
	for _, f := range files {
		if !has[f] {
			t.Errorf("MAP.md doesn't say what %s is for", f)
		}
	}

	// The tests it says to run are there.
	var tests []string
	for _, folder := range append([]string{"."}, sourceFolders...) {
		all, _ := filepath.Glob(folder + "/*_test.go")
		for _, f := range all {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range regexp.MustCompile(`(?m)^func (Test\w+)\(t `).FindAllStringSubmatch(string(b), -1) {
				tests = append(tests, m[1])
			}
		}
	}
	for _, r := range mapTable(t, "To change something about safety") {
		for _, m := range regexp.MustCompile(`-run "?([\w|]+)"?`).FindAllStringSubmatch(r[2], -1) {
			for _, name := range strings.Split(m[1], "|") {
				if !slices.ContainsFunc(tests, func(s string) bool { return strings.Contains(s, name) }) {
					t.Errorf("MAP.md says to run %s, but there's no such test", name)
				}
			}
		}
	}
}

// typed are the programs' parts, checked by Go's own type checker, so a name is
// known for what it is wherever it's used. (Without the few files that are only
// for the browser: they use nothing the others don't.)
type typed struct {
	info map[string]*types.Info // by part
	pkgs map[string]*types.Package
}

func typeCheck(t *testing.T) *typed {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go isn't installed here")
	}
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,GoFiles,Dir", ".")
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v\n%s", err, said.String())
	}
	type listed struct {
		ImportPath, Export, Dir string
		GoFiles                 []string
	}
	all := map[string]listed{}
	var own []listed
	for d := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p listed
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		all[p.ImportPath] = p
		if p.ImportPath == ownCode || strings.HasPrefix(p.ImportPath, ownCode+"/") {
			own = append(own, p)
		}
	}
	fset := token.NewFileSet()
	x := &typed{info: map[string]*types.Info{}, pkgs: map[string]*types.Package{}}
	from := importer.ForCompiler(fset, "gc", func(at string) (io.ReadCloser, error) {
		if all[at].Export == "" {
			return nil, fmt.Errorf("no compiled %s", at)
		}
		return os.Open(all[at].Export)
	})
	for _, p := range own {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		if _, err := (&types.Config{Importer: from}).Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatal(err)
		}
		part := strings.TrimPrefix(strings.TrimPrefix(p.ImportPath, ownCode), "/")
		if part == "" {
			part = "."
		}
		x.info[part] = info
		if x.pkgs[part], err = from.Import(p.ImportPath); part != "." && err != nil {
			t.Fatal(err)
		}
	}
	return x
}

// shown are the names a part shows, with the type in front of its fields and
// methods.
func shown(p *types.Package) map[types.Object]string {
	out := map[types.Object]string{}
	for _, n := range p.Scope().Names() {
		o := p.Scope().Lookup(n)
		if !o.Exported() && o.Pkg() != p {
			continue
		}
		out[o] = n
		tn, ok := o.(*types.TypeName)
		if !ok {
			continue
		}
		if named, ok := tn.Type().(*types.Named); ok {
			for i := 0; i < named.NumMethods(); i++ {
				out[named.Method(i)] = n + "." + named.Method(i).Name()
			}
		}
		if s, ok := tn.Type().Underlying().(*types.Struct); ok {
			for i := 0; i < s.NumFields(); i++ {
				out[s.Field(i)] = n + "." + s.Field(i).Name()
			}
		}
	}
	return out
}

// TestDoors: what the rules, the exchange, the wallet and the watchtower show the
// other parts is what doors.txt says, so nothing new is opened by accident. (Go
// also shows names that only tests use. No program may use those: they aren't in
// the list.)
func TestDoors(t *testing.T) {
	x := typeCheck(t)
	var lines []string
	for _, part := range []string{"rules", "exchange", "wallet", "watchtower"} {
		names := shown(x.pkgs[part])
		by := map[string]map[string]bool{}
		for other, info := range x.info {
			if other == part {
				continue
			}
			for _, o := range info.Uses {
				if o == nil || o.Pkg() != x.pkgs[part] {
					continue
				}
				if f, ok := o.(*types.Func); ok {
					o = f.Origin()
				}
				if v, ok := o.(*types.Var); ok {
					o = v.Origin()
				}
				n, ok := names[o]
				if !ok {
					n = "(inside) " + o.Name()
				}
				if by[n] == nil {
					by[n] = map[string]bool{}
				}
				by[n][strings.Replace(other, ".", "main", 1)] = true
			}
		}
		for n, who := range by {
			var w []string
			for o := range who {
				w = append(w, o)
			}
			sort.Strings(w)
			lines = append(lines, part+"."+n+": "+strings.Join(w, " "))
		}
	}
	sort.Strings(lines)
	if len(lines) < 100 {
		t.Fatalf("found only %d", len(lines))
	}
	const file = "doors.txt"
	if os.Getenv("CASTLEKEEP_DOORS") == "write" {
		if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	was := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")), "\n")
	for _, l := range lines {
		if !slices.Contains(was, l) {
			t.Errorf("a new way in: %s\n\tif it's meant to be there, MAP.md says how to write %s again", l, file)
		}
	}
	for _, l := range was {
		if !slices.Contains(lines, l) {
			t.Errorf("nobody uses this way in any more: %s", l)
		}
	}
}

// TestRulesOnly: outside the rules nobody builds a vault's scripts or payments,
// or looks into one's signatures. (The all-in-one console is both sides at once
// and has its own.)
func TestRulesOnly(t *testing.T) {
	x := typeCheck(t)
	builds := map[string]bool{"NewScriptBuilder": true, "NewControlBlock": true, "NewBaseTapLeaf": true, "AssembleTaprootScriptTree": true, "PayToTaprootScript": true, "ComputeTaprootOutputKey": true}
	for part, info := range x.info {
		if part == "rules" || part == "demo" || part == "nodes" {
			continue
		}
		for id, o := range info.Uses {
			if f, ok := o.(*types.Func); ok && f.Pkg() != nil && strings.HasSuffix(f.Pkg().Path(), "/txscript") && builds[f.Name()] {
				t.Errorf("%s uses %s itself: that belongs in rules/ (%v)", part, id.Name, f.Pkg().Path())
			}
		}
	}
}
