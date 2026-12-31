package wallet

// Encrypted wallet backups kept by the watchtower (separate programs; the
// browser wallet's page offers it, because a browser wallet lives only in
// that browser's storage).
//
// The wallet's name and a password the user chooses are stretched in the
// wallet (scrypt, the same settings as -password files), and three things are
// made from the result:
//
//	encryption key = HMAC-SHA256(k, "encrypt")  AES-256-GCM key; never leaves the wallet
//	id             = HMAC-SHA256(k, "id")       where the watchtower keeps the backup
//	token          = HMAC-SHA256(k, "token")    lets its owner read, replace or delete it;
//	                                             the watchtower keeps only its SHA-256
//
// The watchtower gets the id, the token and the locked file, never the
// password or the key. Anyone who copies the watchtower's data can try
// passwords on their own computer (each try costs one scrypt), so a short or
// common password can be guessed; whoever does has the wallet's keys. The
// exchange never gets a backup: it is the other side of every vault.
//
// The wallet sends a new copy a few seconds after its file changes, at most
// every BackupEvery. Each copy carries a number: the time it was made, in
// milliseconds, or one more than the newest number the wallet knows of if
// that's higher, so a device whose clock is slow can send copies too. It also
// says which wallet file it comes from (Run) and which copy that wallet knew
// of (Known). The watchtower refuses a copy that isn't newer than the one it
// has, or that comes from another place that hasn't seen the newest one, and
// keeps the previous copy as well.
//
// Test networks only. Not audited.

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/store"
	"castlekeep-console/talk"
)

const backupMinPassword = 12

// How long the wallet waits before sending a copy, between copies, and
// before trying again (variables so the tests can shorten them).
var (
	BackupWait  = 3 * time.Second
	BackupEvery = 10 * time.Second
	BackupRetry = 30 * time.Second
	BackupClock = time.Now
)

// ------------------------------------------------------------------ the key

type backupKey struct {
	Enc       []byte
	ID, Token string
}

// NewBackupKey stretches a wallet's name and a password into a backup key.
// It takes about a tenth of a second here and a second or two in a browser.
func NewBackupKey(name, password string) (*backupKey, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || !basics.ValidName(name) {
		return nil, basics.UserErr("Type the wallet's name (letters, digits, - and _).")
	}
	if len([]rune(password)) < backupMinPassword {
		return nil, basics.UserErr("Use a password of at least %d characters, for example four random words.", backupMinPassword)
	}
	k, err := basics.Stretch([]byte(password), []byte("castlekeep-backup-1:"+name))
	if err != nil {
		return nil, err
	}
	return &backupKey{Enc: basics.MacOf(k, "encrypt"), ID: hex.EncodeToString(basics.MacOf(k, "id")), Token: hex.EncodeToString(basics.MacOf(k, "token"))}, nil
}

// BackupPayload is what is locked: the wallet's file and when it was made.
type BackupPayload struct {
	Castlekeep string // "wallet-backup"
	Name       string
	Saved      string // RFC 3339
	Wallet     json.RawMessage
}

// Lock compresses and encrypts a copy. (Its size tells roughly how much the
// wallet has done, compressed or not.)
func (k *backupKey) Lock(p BackupPayload) (nonce, data []byte, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, nil, err
	}
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write(raw)
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	locked, err := basics.Lock(k.Enc, z.Bytes(), "castlekeep-backup:"+k.ID)
	if err != nil {
		return nil, nil, err
	}
	return locked[:basics.LockStart], locked[basics.LockStart:], nil
}

func (k *backupKey) Unlock(nonce, data []byte) (BackupPayload, error) {
	var p BackupPayload
	plain, ok := basics.Unlock(k.Enc, append(nonce[:len(nonce):len(nonce)], data...), "castlekeep-backup:"+k.ID)
	if !ok {
		return p, store.ErrWrongPassword
	}
	if len(plain) > 1 && plain[0] == 0x1f && plain[1] == 0x8b { // (copies made before 24 December 2026 aren't compressed)
		zr, err := gzip.NewReader(bytes.NewReader(plain))
		if err == nil {
			plain, err = io.ReadAll(io.LimitReader(zr, 64<<20))
		}
		if err != nil {
			return p, errors.New("the backup can't be read")
		}
	}
	if err := json.Unmarshal(plain, &p); err != nil || p.Castlekeep != "wallet-backup" || len(p.Wallet) == 0 {
		return p, errors.New("the backup can't be read")
	}
	return p, nil
}

// ------------------------------------------------------------------ the wallet's side

// wBackup is the wallet's backup setting and how sending is going.
type wBackup struct {
	URL, name string
	User      string // the account it belongs to (wallet/accounts.go); "" a backup turned on in the wallet
	Key       *backupKey
	data      []byte // the newest file not sent yet (nil: nothing waiting)
	sent      []byte // the file last sent
	sending   bool   // a goroutine is sending
	last      time.Time
	err       string
	paused    bool       // the watchtower has a newer copy: wait for the user
	line      sync.Mutex // held while a copy is being sent (taken after w.mu, never before it)
	turn      int        // counts saveSafe's copies (changed with w.mu and line held)
	twoStep   bool       // an account with two-step sign-in on (watchtower/twostep.go)

	run   string       // where this wallet's file is kept: a new one each time the wallet is opened from a copy
	known atomic.Int64 // the newest copy's number, as far as this wallet knows
	num   int64        // the same, as it's written in the wallet's file (save)
	tried int64        // the last number used (line held)
	ask   bool         // ask the watchtower for its number first: the user says this wallet is the one that counts (line held)
	again bool         // nothing sent yet since the file was opened: a copy numbered higher can be this wallet's own (line held)
}

type WBackupRec struct {
	URL, Name, ID, Token string
	Key                  []byte
	User                 string `json:",omitempty"` // an account's wallet (wallet/accounts.go)
	TwoStep              bool   `json:",omitempty"` // the account has two-step sign-in on (watchtower/twostep.go)
	Run                  string `json:",omitempty"`
	Num                  int64  `json:",omitempty"` // the newest copy the wallet knew of when this file was saved
}

func newRun() string { return basics.NewToken()[:16] }

// BackupView is the page's view of the backup.
type BackupView struct {
	Available bool // there is a watchtower to keep one
	On        bool
	Name      string // the name it was made under (needed with the password to restore)
	Last      string // when the watchtower last took a copy
	Waiting   bool   // a newer file is waiting to be sent
	Err       string
}

// backupURL is the watchtower a backup goes to (w.mu held): the one in use,
// else the server's.
func (w *Wallet) backupURL() string {
	switch {
	case w.KeptCopy != nil:
		return w.KeptCopy.URL
	case w.Tower != "":
		return w.Tower
	case w.Server != "":
		_, _, t := ServerURLs(w.Server)
		return t
	}
	return ""
}

func BackupCall(url, path string, req, resp any) error {
	return door.CallAs("the watchtower", door.TowerClient, url, path, req, resp)
}

// BackupOn starts keeping an encrypted backup of the wallet on the
// watchtower, under the wallet's name and password. It sends the first copy
// before it returns.
func (w *Wallet) BackupOn(password string) error {
	w.Mu.Lock()
	url, name, on := w.backupURL(), w.Name, w.KeptCopy != nil
	w.Mu.Unlock()
	if on {
		return basics.UserErr("Backups are already on. Use Change password to change it.")
	}
	if w.AccountUser() != "" {
		return basics.UserErr("This wallet belongs to an account, which the server keeps already.")
	}
	if url == "" {
		return basics.UserErr("There's no watchtower to keep a backup: this wallet doesn't use one.")
	}
	if name == "" {
		return basics.UserErr("This wallet has no name, which a backup needs.")
	}
	k, err := NewBackupKey(name, password)
	if err != nil {
		return err
	}
	b := &wBackup{URL: url, name: name, Key: k, run: newRun()}
	if err := w.backupFirst(b); err != nil {
		return err
	}
	w.Mu.Lock()
	w.KeptCopy = b
	w.Keep()
	w.Mu.Unlock()
	return nil
}

// backupFirst sends the first copy under a new key. The copy already has
// the new backup setting in it, so a wallet restored from it carries on
// backing up.
func (w *Wallet) backupFirst(b *wBackup) error {
	w.Mu.Lock()
	rec := w.Record()
	rec.Backup = b.Record()
	data, err := json.MarshalIndent(rec, "", " ")
	w.Mu.Unlock()
	if err != nil {
		return err
	}
	b.line.Lock()
	defer b.line.Unlock()
	if err := b.put(data, true); err != nil {
		return err
	}
	b.last, b.sent = time.Now(), data
	return nil
}

// put locks data and sends it to the watchtower. (b.line held.)
func (b *wBackup) put(data []byte, first bool) error {
	err := b.putOnce(data, first)
	if b.again && err != nil && strings.Contains(err.Error(), "newer copy") {
		// If the program stopped right after it sent a copy, the file doesn't
		// have that copy's number. The clock is usually past it by now, but not
		// if it was fast then and has been set right since.
		var r talk.BackupGetResp
		if BackupCall(b.URL, "/v1/backup/get", talk.BackupGetReq{ID: b.Key.ID, Token: b.Key.Token}, &r) == nil {
			b.again = false
			if r.Run == b.run {
				b.known.Store(max(b.known.Load(), r.Seq))
				err = b.putOnce(data, first)
			}
		}
	}
	if err == nil {
		b.again = false
	}
	return err
}

func (b *wBackup) putOnce(data []byte, first bool) error {
	if b.ask {
		var r talk.BackupGetResp
		if err := BackupCall(b.URL, "/v1/backup/get", talk.BackupGetReq{ID: b.Key.ID, Token: b.Key.Token}, &r); err == nil {
			b.known.Store(max(b.known.Load(), r.Seq))
			b.ask = false
		}
	}
	now, known := BackupClock(), b.known.Load()
	b.tried = max(now.UnixMilli(), known+1, b.tried+1)
	nonce, locked, err := b.Key.Lock(BackupPayload{"wallet-backup", b.name, now.UTC().Format(time.RFC3339), data})
	if err != nil {
		return err
	}
	var r talk.BackupPutResp
	if err := BackupCall(b.URL, "/v1/backup/put", talk.BackupPutReq{ID: b.Key.ID, Token: b.Key.Token, New: first, Seq: b.tried, Nonce: nonce, Data: locked,
		Known: known, Run: b.run}, &r); err != nil {
		return err
	}
	b.known.Store(b.tried)
	return nil
}

// BackupChange moves the backup under a new password: a first copy under the
// new one, then the old one deleted.
func (w *Wallet) BackupChange(password string) error {
	w.Mu.Lock()
	old := w.KeptCopy
	w.Mu.Unlock()
	if old == nil {
		return basics.UserErr("Backups are off.")
	}
	if old.User != "" {
		return basics.UserErr("This wallet belongs to an account: change the account's password instead.")
	}
	k, err := NewBackupKey(old.name, password)
	if err != nil {
		return err
	}
	if k.ID == old.Key.ID {
		return basics.UserErr("That's the password already in use.")
	}
	b := &wBackup{URL: old.URL, name: old.name, Key: k, run: newRun()}
	if err := w.backupFirst(b); err != nil {
		return err
	}
	w.Mu.Lock()
	w.KeptCopy = b
	w.Keep()
	w.Mu.Unlock()
	if err := BackupCall(old.URL, "/v1/backup/delete", talk.BackupDelReq{ID: old.Key.ID, Token: old.Key.Token}, nil); err != nil {
		return basics.UserErr("The backup is under the new password, but the old copy couldn't be deleted (%v). It stays on the watchtower under the old password.", err)
	}
	return nil
}

// BackupOff deletes the backup from the watchtower and stops sending copies.
func (w *Wallet) BackupOff() error {
	w.Mu.Lock()
	b := w.KeptCopy
	w.Mu.Unlock()
	if b == nil {
		return nil
	}
	if b.User != "" {
		return basics.UserErr("This wallet belongs to an account, which the server always keeps. Sign out instead.")
	}
	if err := BackupCall(b.URL, "/v1/backup/delete", talk.BackupDelReq{ID: b.Key.ID, Token: b.Key.Token}, nil); err != nil {
		return basics.UserErr("Couldn't reach the watchtower to delete the backup (%v). Backups stay on; try again.", err)
	}
	w.Mu.Lock()
	if w.KeptCopy == b {
		w.KeptCopy = nil
		w.Keep()
	}
	w.Mu.Unlock()
	return nil
}

// BackupAt makes the backup go to the watchtower at url from now on. The
// browser wallet calls it with the watchtower of the server the page came
// from, which is where the backup was restored from (the same server may be
// reached under another address, and a page may only call its own).
func (w *Wallet) BackupAt(url string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if b := w.KeptCopy; b != nil && url != "" && b.URL != url {
		b.URL, b.err = url, ""
		w.Keep()
	}
}

// BackupResume sends again after the watchtower said it had a newer copy.
func (w *Wallet) BackupResume() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if b := w.KeptCopy; b != nil && b.paused {
		b.paused, b.err = false, ""
		b.line.Lock()
		b.ask = true
		b.line.Unlock()
		if b.data == nil {
			b.data, b.sent = w.LastSaved, nil
		}
		w.backupKick()
	}
}

// Backup reports the backup's state for the page.
func (w *Wallet) Backup() BackupView {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	v := BackupView{Available: w.backupURL() != "", Name: w.Name}
	if b := w.KeptCopy; b != nil {
		v.On, v.Name, v.Err, v.Waiting = true, b.name, b.err, b.data != nil
		if !b.last.IsZero() {
			v.Last = b.last.Local().Format("2 Jan 15:04:05")
		}
	}
	return v
}

// backupSaved is called after the wallet's file changed (w.mu held).
func (w *Wallet) backupSaved(data []byte) {
	if b := w.KeptCopy; b != nil && !b.paused && !bytes.Equal(data, b.sent) {
		b.data = data
		w.backupKick()
	}
}

// backupKick starts the sender if it isn't running (w.mu held).
func (w *Wallet) backupKick() {
	b := w.KeptCopy
	if b == nil || b.sending || b.data == nil {
		return
	}
	b.sending = true
	go w.backupSend(b)
}

// backupSend sends the newest file, then any that came while it was sending,
// waiting BackupWait first (so a burst of changes is one copy) and keeping
// BackupEvery between copies.
func (w *Wallet) backupSend(b *wBackup) {
	time.Sleep(BackupWait)
	for {
		w.Mu.Lock()
		if w.KeptCopy != b || b.paused || b.data == nil {
			b.sending = false
			w.Mu.Unlock()
			return
		}
		data, turn := b.data, b.turn
		b.data = nil
		w.Mu.Unlock()

		var err error
		b.line.Lock()
		old := turn != b.turn // saveSafe sent a newer one meanwhile (wallet/catchup.go)
		if !old {
			err = b.put(data, false)
		}
		b.line.Unlock()
		w.Mu.Lock()
		wait := BackupEvery
		if old {
			wait = 0
		} else if err != nil {
			b.failed(err)
			if b.data == nil {
				b.data = data // send it again
			}
			wait = BackupRetry
		} else {
			b.last, b.err, b.sent = time.Now(), "", data
		}
		w.Mu.Unlock()
		time.Sleep(wait)
	}
}

// failed notes why a copy wasn't taken, and stops sending if the watchtower
// won't take one from this wallet any more.
func (b *wBackup) failed(err error) {
	b.err = err.Error()
	if strings.Contains(b.err, "newer copy") || strings.Contains(b.err, "no backup under") ||
		strings.Contains(b.err, "on another device") || strings.Contains(b.err, "You signed out") {
		b.paused = true
	}
}

func (b *wBackup) Record() *WBackupRec {
	return &WBackupRec{URL: b.URL, Name: b.name, ID: b.Key.ID, Token: b.Key.Token, Key: b.Key.Enc, User: b.User, TwoStep: b.twoStep, Run: b.run, Num: b.num}
}

func (r *WBackupRec) load() *wBackup {
	if r == nil || len(r.Key) != 32 || !talk.BackupIDOK(r.ID, r.Token) {
		return nil
	}
	b := &wBackup{URL: r.URL, name: r.Name, User: r.User, twoStep: r.TwoStep, Key: &backupKey{Enc: r.Key, ID: r.ID, Token: r.Token}, run: r.Run, num: r.Num, again: r.Run != ""}
	if b.run == "" {
		b.run = newRun()
	}
	b.known.Store(b.num)
	return b
}

// backupIn is the backup setting in a wallet's file, or nil.
func backupIn(file []byte) *WBackupRec {
	var s struct{ Backup *WBackupRec }
	if json.Unmarshal(file, &s) != nil {
		return nil
	}
	return s.Backup
}

// OpenedFrom notes in a wallet's file that it's opened from the copy with
// this number, in a new place (num 0: from a file, whose number stays).
func OpenedFrom(file []byte, num int64) ([]byte, error) {
	b := backupIn(file)
	if b == nil {
		return file, nil
	}
	if b.Run = ""; num != 0 {
		b.Num = num
	}
	return withBackup(file, b)
}

func withBackup(file []byte, b *WBackupRec) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(file, &m); err != nil {
		return nil, err
	}
	rec, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	m["Backup"] = rec
	return json.MarshalIndent(m, "", " ")
}

// FetchBackup reads the backup kept under a wallet's name and password on a
// watchtower and returns the wallet's file and when it was made. If the
// newest copy can't be read, it tries the one before.
func FetchBackup(towerURL, name, password string) (wallet []byte, saved string, err error) {
	k, err := NewBackupKey(name, password)
	if err != nil {
		return nil, "", err
	}
	var r talk.BackupGetResp
	if err := BackupCall(towerURL, "/v1/backup/get", talk.BackupGetReq{ID: k.ID, Token: k.Token}, &r); err != nil {
		return nil, "", err
	}
	p, err := k.Unlock(r.Nonce, r.Data)
	if err != nil && len(r.PrevData) > 0 {
		p, err = k.Unlock(r.PrevNonce, r.PrevData)
	}
	if err != nil {
		return nil, "", basics.UserErr("The backup couldn't be opened: %v", err)
	}
	if wallet, err = OpenedFrom(p.Wallet, r.Seq); err != nil {
		return nil, "", basics.UserErr("The backup doesn't hold a wallet file.")
	}
	if t, err := time.Parse(time.RFC3339, p.Saved); err == nil {
		saved = t.Local().Format("2 Jan 2006 15:04")
	}
	return wallet, saved, nil
}

// BackupAPI is the page's /api/backup: GET for the state, POST to change it
// ({"op": "on" | "change" | "off" | "resume", "password": ...}).
func BackupAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var req struct{ Op, Password string }
			json.NewDecoder(r.Body).Decode(&req)
			var err error
			switch req.Op {
			case "on":
				err = w.BackupOn(req.Password)
			case "change":
				err = w.BackupChange(req.Password)
			case "off":
				err = w.BackupOff()
			case "resume":
				w.BackupResume()
			default:
				err = basics.UserErr("Unknown backup action.")
			}
			if err != nil {
				msg := err.Error()
				if !errors.Is(err, basics.ErrUser) {
					msg = "Something went wrong: " + msg
				}
				door.WriteJSON(rw, map[string]any{"error": msg, "backup": w.Backup()})
				return
			}
		}
		door.WriteJSON(rw, map[string]any{"backup": w.Backup()})
	}
}
