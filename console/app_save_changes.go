package main

// Saving only what changed (the exchange and the watchtower). Both save after
// every request, before an answer with a signature in it leaves. Writing the
// whole file each time gets slower with every wallet, so between whole files
// they add a line with just the changes to a second file beside it:
//
//	exchange.json           everything, as it was when this file was written
//	exchange.json.changes   what changed since, one line per save
//
// The first file names the changes that go with it (a random id, also on the
// first line of the second), so changes never end up on another file: not on
// a copy put back by hand, and not when a program stops between writing the
// two. Every line is numbered and has a checksum (with a password it's
// sealed, like the file). A last line that's cut off, because the program
// stopped while writing it, is left out: its save hadn't finished, so nothing
// that depends on it was sent. Any other bad line stops the program.
//
// Now and then (foldEvery, or once the changes are bigger than the file) and
// when the program stops, everything goes into the first file again.
//
// Test networks only. Not audited.

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	changesVersion = 2 // saveVersion of a file with a changes file beside it (older programs refuse it)
	changesName    = ".changes"
	changesHead    = "castlekeep-changes "
	foldSize       = 1 << 20 // changes smaller than this never make it write everything
)

var foldEvery = 10 * time.Minute

// checkSaves makes every save look at everything too, and stop the program if
// it missed a change (tests).
var checkSaves = false

func changesFile(path string) string { return path + changesName }

// ------------------------------------------------------------------ what changed

// change is one change to a saved record: where, and what.
type change struct {
	P []string        // field names, map keys and list positions
	O string          `json:",omitempty"` // "" the value is now V; "-" gone (from a map); "+" V's items are added; "<" only the first N are left; ">" the first N are gone
	V json.RawMessage `json:",omitempty"`
	N int             `json:",omitempty"`
}

type differ struct {
	out  []change
	path []string
	only bool // only whether there's a difference
	any  bool
	err  error
}

// changesBetween lists what's different in b. Neither may change afterwards
// except by being made anew: two pointers or lists that are the same one are
// taken as equal.
func changesBetween(a, b any) ([]change, error) {
	d := &differ{}
	d.walk(reflect.ValueOf(a), reflect.ValueOf(b))
	return d.out, d.err
}

func (d *differ) put(c change) {
	d.any = true
	if d.only {
		return
	}
	c.P = append([]string{}, d.path...)
	d.out = append(d.out, c)
}

func (d *differ) set(v reflect.Value, op string) {
	if d.only {
		d.any = true
		return
	}
	raw, err := json.Marshal(v.Interface())
	if err != nil && d.err == nil {
		d.err = err
	}
	d.put(change{O: op, V: raw})
}

func (d *differ) in(name string, f func()) {
	d.path = append(d.path, name)
	f()
	d.path = d.path[:len(d.path)-1]
}

func same(a, b reflect.Value) bool {
	d := &differ{only: true}
	d.walk(a, b)
	return !d.any
}

var (
	jsonMade = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMade = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
)

// whole: values of this type are only ever saved as a whole.
func whole(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonMade) || p.Implements(textMade)
}

func (d *differ) walk(a, b reflect.Value) {
	if d.only && d.any {
		return
	}
	t := b.Type()
	if t.Kind() != reflect.Pointer && whole(t) {
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			d.set(b, "")
		}
		return
	}
	switch t.Kind() {
	case reflect.Pointer:
		switch {
		case a.Pointer() == b.Pointer():
		case a.IsNil() || b.IsNil():
			d.set(b, "")
		default:
			d.walk(a.Elem(), b.Elem())
		}
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if f := t.Field(i); f.IsExported() && f.Tag.Get("json") != "-" {
				d.in(f.Name, func() { d.walk(a.Field(i), b.Field(i)) })
			}
		}
	case reflect.Map:
		d.walkMap(a, b)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			if !bytes.Equal(a.Bytes(), b.Bytes()) {
				d.set(b, "")
			}
			return
		}
		d.walkList(a, b)
	case reflect.String:
		if a.String() != b.String() {
			d.set(b, "")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if a.Int() != b.Int() {
			d.set(b, "")
		}
	case reflect.Bool:
		if a.Bool() != b.Bool() {
			d.set(b, "")
		}
	default:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			d.set(b, "")
		}
	}
}

func (d *differ) walkMap(a, b reflect.Value) {
	if a.Len() == 0 && b.Len() == 0 {
		return
	}
	// The big ones quickly.
	for _, same := range sameMaps {
		if same(a.Interface(), b.Interface()) {
			return
		}
	}
	for it := b.MapRange(); it.Next(); {
		k, v := it.Key(), it.Value()
		was := a.MapIndex(k)
		if was.IsValid() && v.Kind() == reflect.Pointer && was.Pointer() == v.Pointer() {
			continue // (most of a big map)
		}
		d.in(keyText(k), func() {
			if was.IsValid() {
				d.walk(was, v)
			} else {
				d.set(v, "")
			}
		})
	}
	for it := a.MapRange(); it.Next(); {
		if k := it.Key(); !b.MapIndex(k).IsValid() {
			d.in(keyText(k), func() { d.put(change{O: "-"}) })
		}
	}
}

// sameMaps are the kinds of maps that are compared quickly. The exchange adds
// its big ones (compareFast).
var sameMaps = []func(a, b any) bool{sameKind[string, int64], sameKind[string, string]}

func sameKind[K, V comparable](a, b any) bool {
	now, ok := b.(map[K]V)
	return ok && sameMap(a.(map[K]V), now)
}

// compareFast: maps like this one are big, and what's in them never changes in
// place (a new record takes the old one's).
func compareFast[K, V comparable](map[K]V) { sameMaps = append(sameMaps, sameKind[K, V]) }

func sameMap[K, V comparable](a, b map[K]V) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if was, ok := a[k]; !ok || was != v {
			return false
		}
	}
	return true
}

func keyText(k reflect.Value) string {
	if k.Kind() == reflect.String {
		return k.String()
	}
	return strconv.FormatInt(k.Int(), 10)
}

func (d *differ) walkList(a, b reflect.Value) {
	la, lb := a.Len(), b.Len()
	if la == lb && (la == 0 || a.Pointer() == b.Pointer()) {
		return
	}
	if la == 0 || lb == 0 || d.only && la != lb {
		d.set(b, "")
		return
	}
	// A list that keeps only its newest: the first few are gone.
	if gone := d.shifted(a, b); gone > 0 {
		d.put(change{O: ">", N: gone})
		a, la = a.Slice(gone, la), la-gone
	}
	start := len(d.out)
	for i := 0; i < la && i < lb; i++ {
		d.in(strconv.Itoa(i), func() { d.walk(a.Index(i), b.Index(i)) })
	}
	switch {
	case lb < la:
		d.put(change{O: "<", N: lb})
	case lb > la:
		d.set(b.Slice(la, lb), "+")
	}
	if n := len(d.out) - start; n > 8 && n > lb/2 { // shorter to save it whole
		d.out = d.out[:start]
		d.set(b, "")
	}
}

func (d *differ) shifted(a, b reflect.Value) int {
	la, lb := a.Len(), b.Len()
	if d.only || same(a.Index(0), b.Index(0)) {
		return 0
	}
next:
	for k := 1; k <= 3 && k < la; k++ {
		if la-k > lb {
			continue
		}
		for i := k; i < la; i++ {
			if !same(a.Index(i), b.Index(i-k)) {
				continue next
			}
		}
		return k
	}
	return 0
}

var errBadChange = errors.New("a saved change doesn't fit the file")

// makeChanges puts saved changes into the record that to points at.
func makeChanges(to any, cs []change) error {
	for _, c := range cs {
		if err := makeChange(reflect.ValueOf(to).Elem(), c.P, c); err != nil {
			return err
		}
	}
	return nil
}

func makeChange(v reflect.Value, p []string, c change) error {
	if v.Kind() == reflect.Pointer && (len(p) > 0 || c.O != "") {
		if v.IsNil() {
			return errBadChange
		}
		return makeChange(v.Elem(), p, c)
	}
	if len(p) == 0 {
		return changeHere(v, c)
	}
	switch v.Kind() {
	case reflect.Struct:
		f := v.FieldByName(p[0])
		if !f.IsValid() {
			return nil // a field this version doesn't have, as in the file itself
		}
		return makeChange(f, p[1:], c)
	case reflect.Map:
		k := reflect.New(v.Type().Key()).Elem()
		if k.Kind() == reflect.String {
			k.SetString(p[0])
		} else if n, err := strconv.ParseInt(p[0], 10, 64); err == nil {
			k.SetInt(n)
		} else {
			return errBadChange
		}
		was := v.MapIndex(k)
		if len(p) == 1 && c.O == "-" {
			if !was.IsValid() {
				return errBadChange
			}
			v.SetMapIndex(k, reflect.Value{})
			return nil
		}
		e := reflect.New(v.Type().Elem()).Elem()
		if was.IsValid() {
			e.Set(was)
		} else if len(p) > 1 || c.O != "" {
			return errBadChange
		}
		if err := makeChange(e, p[1:], c); err != nil {
			return err
		}
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		v.SetMapIndex(k, e)
		return nil
	case reflect.Slice:
		i, err := strconv.Atoi(p[0])
		if err != nil || i < 0 || i >= v.Len() {
			return errBadChange
		}
		return makeChange(v.Index(i), p[1:], c)
	}
	return errBadChange
}

func changeHere(v reflect.Value, c change) error {
	if c.O == "" {
		now := reflect.New(v.Type())
		if err := json.Unmarshal(c.V, now.Interface()); err != nil {
			return err
		}
		v.Set(now.Elem())
		return nil
	}
	if v.Kind() != reflect.Slice || c.N < 0 || c.N > v.Len() {
		return errBadChange
	}
	switch c.O {
	case "+":
		more := reflect.New(v.Type())
		if err := json.Unmarshal(c.V, more.Interface()); err != nil {
			return err
		}
		v.Set(reflect.AppendSlice(v, more.Elem()))
	case "<":
		v.Set(v.Slice(0, c.N))
	case ">":
		v.Set(v.Slice(c.N, v.Len()))
	default:
		return errBadChange
	}
	return nil
}

// ------------------------------------------------------------------ the changes file

// changeLog is a program's changes file.
type changeLog struct {
	file string    // the whole file it goes with ("": the next save writes everything)
	id   string    // names it, in both files
	n    int       // lines so far
	size int64     // bytes so far
	base int64     // the size of the whole file
	at   time.Time // when the whole file was written
}

// goes is whether changes to file can be added to it.
func (l *changeLog) goes(file string) bool { return l.file != "" && l.file == file }

// due: time to write everything again.
func (l *changeLog) due(now time.Time) bool {
	return l.n > 0 && (now.Sub(l.at) >= foldEvery || l.size > foldSize && l.size > l.base)
}

// begin writes the whole file (made by data, which gets the id it has to
// name) and starts an empty changes file for it.
func (l *changeLog) begin(file string, data func(id string) ([]byte, error)) error {
	l.file = ""
	id := newID() + newID()
	all, err := data(id)
	if err != nil {
		return err
	}
	if err := writeStored(file, all); err != nil {
		return err
	}
	// From here the old changes file goes with no file: everything is in this one.
	if err := writeStored(changesFile(file), []byte(changesHead+id+"\n")); err != nil {
		return err
	}
	*l = changeLog{file: file, id: id, base: int64(len(all)), at: time.Now()}
	return nil
}

// add writes one line of changes. After an error the next save has to write
// everything: this line may be there in part.
func (l *changeLog) add(cs []change, k *sealKey) error {
	data, err := json.Marshal(cs)
	if err != nil {
		return err
	}
	line, err := changeLine(l.id, l.n, data, k)
	if err != nil {
		return err
	}
	file := l.file
	l.file = ""
	if err := addStored(changesFile(file), line); err != nil {
		return err
	}
	l.file, l.n, l.size = file, l.n+1, l.size+int64(len(line))
	return nil
}

func changeName(id string, n int) string { return "castlekeep-changes:" + id + ":" + strconv.Itoa(n) }

func changeSum(id string, n int, data []byte) string {
	h := sha256.New()
	h.Write([]byte(changeName(id, n) + ":"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// changeLine is a line of the file: its number, its checksum and the changes,
// or with a password its number, "sealed" and the changes sealed.
func changeLine(id string, n int, data []byte, k *sealKey) ([]byte, error) {
	if k == nil {
		return []byte(fmt.Sprintf("%d %s %s\n", n, changeSum(id, n, data), data)), nil
	}
	gcm, err := k.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nonce, nonce, data, []byte(changeName(id, n)))
	return []byte(fmt.Sprintf("%d sealed %s\n", n, base64.StdEncoding.EncodeToString(sealed))), nil
}

func (k *sealKey) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// onStop runs f when the program is asked to stop (Ctrl+C, or a service
// manager), then ends it. Asked again, it ends at once.
func onStop(f func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		signal.Stop(sig)
		f()
		os.Exit(0)
	}()
}

// readLine is changeLine backwards.
func readLine(id string, n int, line string, k *sealKey) ([]change, bool) {
	part := strings.SplitN(line, " ", 3)
	if len(part) != 3 || part[0] != strconv.Itoa(n) {
		return nil, false
	}
	data := []byte(part[2])
	if part[1] == "sealed" {
		if k == nil {
			return nil, false
		}
		gcm, err := k.gcm()
		if err != nil {
			return nil, false
		}
		raw, err := base64.StdEncoding.DecodeString(part[2])
		if err != nil || len(raw) < gcm.NonceSize() {
			return nil, false
		}
		if data, err = gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(changeName(id, n))); err != nil {
			return nil, false
		}
	} else if part[1] != changeSum(id, n, data) || k != nil {
		return nil, false // (a file with a password has no plain changes)
	}
	var cs []change
	return cs, json.Unmarshal(data, &cs) == nil
}

// readChanges reads the changes that go with the file at path, which names
// id ("": none), and hands each line's to use, in order. Changes that go
// with another file are moved aside, never used and never deleted.
func readChanges(path, id string, k *sealKey, use func([]change) error) error {
	name := changesFile(path)
	data, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		if id != "" {
			fmt.Println("There's no", name+", which goes with", path+". The last few minutes before the program stopped may be missing.")
		}
		return nil
	}
	if err != nil {
		return err
	}
	in := bufio.NewReader(bytes.NewReader(data))
	head, _ := in.ReadString('\n')
	if id == "" || head != changesHead+id+"\n" {
		if _, err := in.Peek(1); err != nil {
			return nil // nothing in it
		}
		old, err := setAside(name)
		if err != nil {
			return fmt.Errorf("%s goes with another file and couldn't be moved aside: %v", name, err)
		}
		fmt.Println(name, "goes with another file, so it isn't used. It's kept as", old)
		return nil
	}
	for n := 0; ; n++ {
		line, err := in.ReadString('\n')
		if line == "" {
			return nil
		}
		if err != nil {
			fmt.Println("The last change in", name, "was cut off when the program stopped, so it's left out.")
			return nil
		}
		cs, ok := readLine(id, n, line[:len(line)-1], k)
		if !ok {
			return fmt.Errorf("%s is damaged at line %d", name, n+2)
		}
		if err := use(cs); err != nil {
			return fmt.Errorf("%s, line %d: %v", name, n+2, err)
		}
	}
}
