//go:build !js

package main

// ../update.sh with a stand-in server: git is real, but su, systemctl, curl
// and go only write down that they were called.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	script, err := os.ReadFile(filepath.Join("..", "update.sh"))
	if err != nil {
		t.Skip("update.sh isn't here")
	}
	dir := t.TempDir()
	home, app, usr, bin := filepath.Join(dir, "hub"), filepath.Join(dir, "app"), filepath.Join(dir, "usr"), filepath.Join(dir, "bin")
	log := filepath.Join(dir, "log")
	slash := filepath.ToSlash
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
	git := func(in string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com", "-c", "core.autocrlf=false", "-C", in}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// The built program is the text of its source, with the Go that built it.
	goStub := func(name string) string {
		return "#!/bin/sh\ncase $1 in version) echo go version " + name + " linux/amd64;; build) grep -q broken main.go && { echo no; exit 1; }; { cat main.go; echo built with " + name + "; } > $3; chmod +x $3;; esac\n"
	}
	write(filepath.Join(bin, "id"), "#!/bin/sh\necho 0\n")
	write(filepath.Join(bin, "su"), "#!/bin/sh\nexec sh -c \"$4\"\n") // su - user -c command
	write(filepath.Join(bin, "systemctl"), "#!/bin/sh\necho \"$@\" >> "+slash(log)+"\n[ \"$1\" != is-active ] || [ ! -f "+slash(dir)+"/bad ]\n")
	write(filepath.Join(bin, "curl"), "#!/bin/sh\nprintf 200\n")
	write(filepath.Join(bin, "sleep"), "#!/bin/sh\n")
	write(filepath.Join(bin, "go"), goStub("go1.22.2"))

	version := func(text string) string {
		write(filepath.Join(home, "console", "main.go"), text+"\n")
		git(home, "add", "-A")
		git(home, "commit", "-q", "-m", "Version "+text)
		return git(home, "rev-parse", "--short", "HEAD")
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	git(home, "init", "-q", "-b", "main")
	one := version("one")
	git(dir, "clone", "-q", "-c", "core.autocrlf=false", home, app)
	console := filepath.Join(app, "console")
	write(filepath.Join(console, "castlekeep"), "one")
	write(filepath.Join(console, "castlekeep.built"), one+"\n")
	run := func(want int, args ...string) string {
		t.Helper()
		os.Remove(log)
		c := exec.Command(sh, append([]string{"-s", "--"}, args...)...)
		c.Stdin = strings.NewReader(string(script))
		c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "CASTLEKEEP_APP="+slash(app), "CASTLEKEEP_USR="+slash(usr))
		out, err := c.CombinedOutput()
		if got := c.ProcessState.ExitCode(); got != want {
			t.Fatalf("update.sh %v ended with %d (%v):\n%s", args, got, err, out)
		}
		return string(out)
	}
	says := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Fatalf("doesn't say %q:\n%s", p, out)
			}
		}
	}
	program := func(text, built string) {
		t.Helper()
		if got := read(filepath.Join(console, "castlekeep")); got != text {
			t.Fatalf("the program is %q, want %q", got, text)
		}
		if got := read(filepath.Join(console, "castlekeep.built")); got != built {
			t.Fatalf("it's called %q, want %q", got, built)
		}
	}

	says(run(0), "Already running")
	says(run(1, "-back"), "no earlier version")
	two := version("two")
	says(run(0), "- Version two", "go1.22.2", "Done: version "+two, "update.sh -back")
	program("two\nbuilt with go1.22.2", two)
	if s := read(log); !strings.Contains(s, "restart castlekeep-chains castlekeep-exchange") {
		t.Fatalf("not restarted: %q", s)
	}

	// Going back: the program and the sources, and only once.
	says(run(0, "-back"), "Going back from "+two+" to "+one, "is running again")
	program("one", one)
	if s := read(filepath.Join(console, "main.go")); s != "one" {
		t.Fatalf("the sources are still at %q", s)
	}
	if !strings.Contains(read(log), "restart") {
		t.Fatal("going back didn't restart anything")
	}
	says(run(1, "-back"), "no earlier version")

	// And forward again. Building the same version twice keeps the one before it.
	run(0)
	run(0, "-again")
	program("two\nbuilt with go1.22.2", two)
	if s := read(filepath.Join(console, "castlekeep.before")); s != "one" {
		t.Fatalf("the version kept is %q", s)
	}

	// A version that can't be built changes nothing; one that doesn't start says how to go back.
	version("broken")
	says(run(1), "The build failed")
	program("two\nbuilt with go1.22.2", two)
	three := version("three")
	write(filepath.Join(dir, "bad"), "")
	says(run(1), "didn't start", "update.sh -back")
	os.Remove(filepath.Join(dir, "bad"))
	says(run(0, "-back"), "to "+two)
	program("two\nbuilt with go1.22.2", two)

	// A newer Go beside the usual one is used, if it has all that's needed.
	for v, loader := range map[string]string{"go-1.9": "lib/go-1.9/misc", "go-1.26": "share/go-1.26/lib", "go-1.27": ""} {
		write(filepath.Join(usr, "lib", v, "bin", "go"), goStub(v))
		if loader != "" {
			write(filepath.Join(usr, filepath.FromSlash(loader), "wasm", "wasm_exec.js"), "")
		}
	}
	says(run(0), "with go-1.26", "Done: version "+three)
	program("three\nbuilt with go-1.26", three)
	// Someone's own change to a file that would be lost is left alone.
	write(filepath.Join(console, "main.go"), "mine\n")
	says(run(1, "-back"), "couldn't go back", "Nothing was changed")
	program("three\nbuilt with go-1.26", three)
}
