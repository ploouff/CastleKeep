//go:build !js

package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The changes file: cut off, damaged, moved to another file, sealed.
func TestChangesFile(t *testing.T) {
	pass, err := NewSealKey([]byte("a good password"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSealKey([]byte("another password"))
	for name, k := range map[string]*SealKey{"plain": nil, "sealed": pass} {
		k := k
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "x.json")
			var l ChangeLog
			id := ""
			if err := l.Begin(file, func(i string) ([]byte, error) { id = i; return []byte("{}"), nil }); err != nil {
				t.Fatal(err)
			}
			const lines = 5
			for i := 0; i < lines; i++ {
				if !l.Goes(file) {
					t.Fatal("the changes don't go with the file")
				}
				if err := l.Add([]Change{{P: []string{"secret"}, O: "+", N: i}}, k); err != nil {
					t.Fatal(err)
				}
			}
			good, _ := os.ReadFile(ChangesFile(file))
			if bytes.Contains(good, []byte("secret")) != (k == nil) {
				t.Fatalf("the file should be readable only without a password:\n%s", good)
			}
			read := func(data []byte, id string, k *SealKey) (n int, err error) {
				if err := os.WriteFile(ChangesFile(file), data, 0o600); err != nil {
					t.Fatal(err)
				}
				err = ReadChanges(file, id, k, func(cs []Change) error {
					if len(cs) != 1 || cs[0].N != n {
						t.Fatalf("line %d gave %+v", n, cs)
					}
					n++
					return nil
				})
				return
			}
			if n, err := read(good, id, k); n != lines || err != nil {
				t.Fatalf("%d lines, %v", n, err)
			}
			// Cut off anywhere: the whole lines before it count.
			head := bytes.IndexByte(good, '\n') + 1
			for at := head; at < len(good); at++ {
				if n, err := read(good[:at], id, k); err != nil || n != bytes.Count(good[:at], []byte("\n"))-1 {
					t.Fatalf("cut at %d: %d lines, %v", at, n, err)
				}
			}
			// One wrong character anywhere in a finished line stops it. (Not in
			// the line ends: two lines in one is a wrong line too, except the last.)
			for at := head; at < len(good)-1; at++ {
				bad := append([]byte{}, good...)
				if bad[at] ^= 1; bad[at] == '\n' || good[at] == '\n' {
					continue
				}
				if n, err := read(bad, id, k); err == nil {
					t.Fatalf("a wrong character at %d wasn't noticed (%d lines)", at, n)
				}
			}
			// Lines missing, twice or in another order.
			l5 := bytes.SplitAfter(good, []byte("\n"))
			for _, order := range [][]int{{0, 2, 3}, {0, 1, 1}, {0, 2, 1}} {
				var bad []byte
				for _, i := range order {
					bad = append(bad, l5[i]...)
				}
				if _, err := read(bad, id, k); err == nil {
					t.Fatalf("lines %v weren't noticed", order)
				}
			}
			if k != nil {
				if _, err := read(good, id, other); err == nil {
					t.Fatal("another password opened it")
				}
				if _, err := read(good, id, nil); err == nil {
					t.Fatal("it opened without a password")
				}
				fake, _ := ChangeLine(id, lines, []byte(`[{"P":["x"]}]`), nil)
				if _, err := read(append(append([]byte{}, good...), fake...), id, k); err == nil {
					t.Fatal("a plain line was taken in a sealed file")
				}
			}
			// With another file they're kept, not used.
			for _, id := range []string{"", "another"} {
				if n, err := read(good, id, k); n != 0 || err != nil {
					t.Fatalf("with another file: %d lines, %v", n, err)
				}
				old, _ := filepath.Glob(ChangesFile(file) + ".old-*")
				if len(old) != 1 {
					t.Fatalf("kept: %v", old)
				}
				if kept, _ := os.ReadFile(old[0]); !bytes.Equal(kept, good) {
					t.Fatal("the changes weren't kept")
				}
				os.Remove(old[0])
			}
			// Missing, or nothing in it: nothing to do.
			if n, err := read([]byte(ChangesHead+id+"\n"), id, k); n != 0 || err != nil {
				t.Fatal(n, err)
			}
			os.Remove(ChangesFile(file))
			if err := ReadChanges(file, id, k, nil); err != nil {
				t.Fatal(err)
			}
			// It isn't made again by itself, and after an error everything is written.
			if err := l.Add([]Change{{}}, k); err == nil || l.Goes(file) {
				t.Fatalf("added to a missing file: %v", err)
			}
		})
	}
}
