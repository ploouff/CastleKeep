//go:build !js

package main

// Saving only what changed (app_save_changes.go).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Every save in every test also looks at everything, to see that it missed nothing.
func init() { checkSaves = true }

type chThing struct {
	ID    int
	Name  string
	Sig   []byte
	Small *chThing
	Many  []chThing
	Notes []string
	Yes   bool
	Named map[string]int64
}

type chAll struct {
	Things map[string]*chThing
	ByNo   map[int]*chThing
	List   []chThing
	Two    [2][]byte
	Tower  towerSave
	Out    genRec
}

// randomly changes one thing somewhere in v, or a few.
func randomly(r *rand.Rand, v reflect.Value, deep int) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || r.Intn(6) == 0 {
			if deep <= 0 || !v.IsNil() && r.Intn(2) == 0 {
				v.SetZero()
				return
			}
			v.Set(reflect.New(v.Type().Elem()))
			for i := 0; i < 4; i++ {
				randomly(r, v.Elem(), deep-1)
			}
			return
		}
		now := reflect.New(v.Type().Elem()) // made again, as the programs do
		now.Elem().Set(v.Elem())
		randomly(r, now.Elem(), deep-1)
		v.Set(now)
	case reflect.Struct:
		if whole(v.Type()) || v.NumField() == 0 {
			return
		}
		if f := r.Intn(v.NumField()); v.Type().Field(f).IsExported() {
			randomly(r, v.Field(f), deep-1)
		}
	case reflect.Map:
		now := reflect.MakeMap(v.Type())
		for it := v.MapRange(); it.Next(); {
			now.SetMapIndex(it.Key(), it.Value())
		}
		k := reflect.New(v.Type().Key()).Elem()
		if k.Kind() == reflect.String {
			k.SetString([]string{"a", "b", "a/b", "ü \"x\"", ""}[r.Intn(5)])
		} else {
			k.SetInt(int64(r.Intn(5) - 1))
		}
		e := reflect.New(v.Type().Elem()).Elem()
		if was := now.MapIndex(k); was.IsValid() {
			if r.Intn(4) == 0 {
				now.SetMapIndex(k, reflect.Value{})
				v.Set(now)
				return
			}
			e.Set(was)
		}
		randomly(r, e, deep-1)
		if e.Kind() != reflect.Pointer || !e.IsNil() {
			now.SetMapIndex(k, e)
		}
		v.Set(now)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, r.Intn(5))
			r.Read(b)
			v.SetBytes(b)
			return
		}
		now := reflect.AppendSlice(reflect.MakeSlice(v.Type(), 0, v.Len()+1), v)
		n := now.Len()
		switch op := r.Intn(6); {
		case op < 3 || n == 0:
			e := reflect.New(v.Type().Elem()).Elem()
			if e.Kind() == reflect.Pointer {
				e.Set(reflect.New(e.Type().Elem()))
			}
			randomly(r, e, deep-1)
			if e.Kind() != reflect.Pointer || !e.IsNil() {
				now = reflect.Append(now, e)
			}
		case op == 3:
			if e := now.Index(r.Intn(n)); e.Kind() != reflect.Pointer {
				randomly(r, e, deep-1)
			}
		case op == 4:
			now = now.Slice(r.Intn(min(n, 4)), n)
		default:
			now = now.Slice(0, r.Intn(n+1))
		}
		v.Set(now)
	case reflect.Array:
		randomly(r, v.Index(r.Intn(v.Len())), deep-1)
	case reflect.String:
		v.SetString(fmt.Sprintf("text %d\n", r.Intn(9)))
	case reflect.Int, reflect.Int64:
		v.SetInt(r.Int63() - r.Int63())
	case reflect.Bool:
		v.SetBool(!v.Bool())
	}
}

// plain is v as it comes out of a file (where nothing and an empty list are the same).
func plain(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var all interface{}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&all); err != nil {
		t.Fatal(err)
	}
	var tidy func(v interface{}) interface{}
	tidy = func(v interface{}) interface{} {
		switch v := v.(type) {
		case map[string]interface{}:
			for k, e := range v {
				if e = tidy(e); e == nil {
					delete(v, k)
				} else {
					v[k] = e
				}
			}
			if len(v) == 0 {
				return nil // an empty map is like none
			}
		case []interface{}:
			if len(v) == 0 {
				return nil
			}
			for i := range v {
				v[i] = tidy(v[i])
			}
		case string:
			if v == "" {
				return nil
			}
		}
		return v
	}
	data, _ = json.MarshalIndent(tidy(all), "", " ")
	return string(data)
}

func TestChanges(t *testing.T) {
	kinds := map[string]int{}
	for seed := int64(1); seed <= 60; seed++ {
		r := rand.New(rand.NewSource(seed))
		var now, file chAll
		for step := 0; step < 150; step++ {
			was := now
			for i := r.Intn(4); i >= 0; i-- {
				randomly(r, reflect.ValueOf(&now).Elem(), 6)
			}
			cs, err := changesBetween(was, now)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cs {
				kinds[c.O]++
			}
			data, _ := json.Marshal(cs)
			var back []change
			if err := json.Unmarshal(data, &back); err != nil {
				t.Fatal(err)
			}
			if err := makeChanges(&file, back); err != nil {
				t.Fatalf("seed %d step %d: %v\n%s", seed, step, err, data)
			}
			if a, b := plain(t, now), plain(t, file); a != b {
				x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
				i := 0
				for i < min(len(x), len(y)) && x[i] == y[i] {
					i++
				}
				from := max(0, i-8)
				t.Fatalf("seed %d step %d: changes\n%s\nshould give\n%s\nbut gave\n%s", seed, step, data,
					strings.Join(x[from:min(len(x), i+4)], "\n"), strings.Join(y[from:min(len(y), i+4)], "\n"))
			}
			if more, _ := changesBetween(now, now); len(more) > 0 {
				t.Fatalf("seed %d step %d: nothing changed, but %+v", seed, step, more)
			}
		}
	}
	t.Log("kinds of changes:", kinds)
	for _, k := range []string{"", "-", "+", "<", ">"} {
		if kinds[k] == 0 {
			t.Errorf("no change of the kind %q was tried", k)
		}
	}
	for _, c := range []change{{P: []string{"List", "7"}, V: []byte("{}")}, {P: []string{"Things", "zz"}, O: "-"}, {P: []string{"List"}, O: "<", N: 5},
		{P: []string{"List"}, O: "?"}, {P: []string{"Things", "zz", "ID"}, V: []byte("1")}, {P: []string{"List"}, V: []byte("{")}, {P: []string{"List", "-1"}, V: []byte("{}")}} {
		if err := makeChanges(&chAll{}, []change{c}); err == nil {
			t.Errorf("a change that doesn't fit was made: %+v", c)
		}
	}
	if err := makeChanges(&chAll{}, []change{{P: []string{"Newer"}, V: []byte("1")}}); err != nil {
		t.Errorf("a field of a newer version: %v", err)
	}
}

// The changes file: cut off, damaged, moved to another file, sealed.
func TestChangesFile(t *testing.T) {
	pass, err := newSealKey([]byte("a good password"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := newSealKey([]byte("another password"))
	for name, k := range map[string]*sealKey{"plain": nil, "sealed": pass} {
		k := k
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "x.json")
			var l changeLog
			id := ""
			if err := l.begin(file, func(i string) ([]byte, error) { id = i; return []byte("{}"), nil }); err != nil {
				t.Fatal(err)
			}
			const lines = 5
			for i := 0; i < lines; i++ {
				if !l.goes(file) {
					t.Fatal("the changes don't go with the file")
				}
				if err := l.add([]change{{P: []string{"secret"}, O: "+", N: i}}, k); err != nil {
					t.Fatal(err)
				}
			}
			good, _ := os.ReadFile(changesFile(file))
			if bytes.Contains(good, []byte("secret")) != (k == nil) {
				t.Fatalf("the file should be readable only without a password:\n%s", good)
			}
			read := func(data []byte, id string, k *sealKey) (n int, err error) {
				if err := os.WriteFile(changesFile(file), data, 0o600); err != nil {
					t.Fatal(err)
				}
				err = readChanges(file, id, k, func(cs []change) error {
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
				fake, _ := changeLine(id, lines, []byte(`[{"P":["x"]}]`), nil)
				if _, err := read(append(append([]byte{}, good...), fake...), id, k); err == nil {
					t.Fatal("a plain line was taken in a sealed file")
				}
			}
			// With another file they're kept, not used.
			for _, id := range []string{"", "another"} {
				if n, err := read(good, id, k); n != 0 || err != nil {
					t.Fatalf("with another file: %d lines, %v", n, err)
				}
				old, _ := filepath.Glob(changesFile(file) + ".old-*")
				if len(old) != 1 {
					t.Fatalf("kept: %v", old)
				}
				if kept, _ := os.ReadFile(old[0]); !bytes.Equal(kept, good) {
					t.Fatal("the changes weren't kept")
				}
				os.Remove(old[0])
			}
			// Missing, or nothing in it: nothing to do.
			if n, err := read([]byte(changesHead+id+"\n"), id, k); n != 0 || err != nil {
				t.Fatal(n, err)
			}
			os.Remove(changesFile(file))
			if err := readChanges(file, id, k, nil); err != nil {
				t.Fatal(err)
			}
			// It isn't made again by itself, and after an error everything is written.
			if err := l.add([]change{{}}, k); err == nil || l.goes(file) {
				t.Fatalf("added to a missing file: %v", err)
			}
		})
	}
}

// TestSavedFillPlace: an offer's record says which fill it's for by its place
// in the list of fills. When one before it leaves the list, the record of a
// vault that nobody touched has to follow.
func TestSavedFillPlace(t *testing.T) {
	first, mine := &fillLeg{order: &bookOrder{id: 1}}, &fillLeg{order: &bookOrder{id: 2}}
	x := &Exchange{books: map[string]*book{"eth": {legs: []*fillLeg{first, mine}}}}
	v := &xEthVault{id: big.NewInt(1), vaultBase: vaultBase{chain: "eth"}, pend: &xEthPend{deal: deal{kind: "order", leg: mine}}}
	if r := x.ethVaultRecord(v, false); r.Pend.Leg != 2 {
		t.Fatalf("the offer's fill is saved as number %d, not 2", r.Pend.Leg)
	}
	x.books["eth"].legs = []*fillLeg{mine}
	if r := x.ethVaultRecord(v, false); r.Pend.Leg != 1 {
		t.Fatalf("a fill before it is gone, and it's still saved as number %d", r.Pend.Leg)
	}
}
