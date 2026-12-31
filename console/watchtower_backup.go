package main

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
// every backupEvery. Each copy carries a number: the time it was made, in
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
	http "castlekeep-console/nethttp"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/scrypt"
)

const (
	backupMinPassword = 12
	backupMax         = 2 << 20 // the largest locked copy a watchtower keeps (they're compressed: lock)
)

// How long the wallet waits before sending a copy, between copies, and
// before trying again (variables so the tests can shorten them).
var (
	backupWait  = 3 * time.Second
	backupEvery = 10 * time.Second
	backupRetry = 30 * time.Second
	backupClock = time.Now
)

// ------------------------------------------------------------------ the key

type backupKey struct {
	enc       []byte
	ID, Token string
}

// newBackupKey stretches a wallet's name and a password into a backup key.
// It takes about a tenth of a second here and a second or two in a browser.
func newBackupKey(name, password string) (*backupKey, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || !validName(name) {
		return nil, userErr("Type the wallet's name (letters, digits, - and _).")
	}
	if len([]rune(password)) < backupMinPassword {
		return nil, userErr("Use a password of at least %d characters, for example four random words.", backupMinPassword)
	}
	k, err := scrypt.Key([]byte(password), []byte("castlekeep-backup-1:"+name), sealN, sealR, sealP, 32)
	if err != nil {
		return nil, err
	}
	mac := func(label string) []byte {
		h := hmac.New(sha256.New, k)
		h.Write([]byte(label))
		return h.Sum(nil)
	}
	return &backupKey{enc: mac("encrypt"), ID: hex.EncodeToString(mac("id")), Token: hex.EncodeToString(mac("token"))}, nil
}

// backupPayload is what is locked: the wallet's file and when it was made.
type backupPayload struct {
	Castlekeep string // "wallet-backup"
	Name       string
	Saved      string // RFC 3339
	Wallet     json.RawMessage
}

func (k *backupKey) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.enc)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// lock compresses and encrypts a copy. (Its size tells roughly how much the
// wallet has done, compressed or not.)
func (k *backupKey) lock(p backupPayload) (nonce, data []byte, err error) {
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
	plain := z.Bytes()
	g, err := k.gcm()
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, g.Seal(nil, nonce, plain, []byte("castlekeep-backup:"+k.ID)), nil
}

func (k *backupKey) unlock(nonce, data []byte) (backupPayload, error) {
	var p backupPayload
	g, err := k.gcm()
	if err != nil {
		return p, err
	}
	if len(nonce) != g.NonceSize() {
		return p, errWrongPassword
	}
	plain, err := g.Open(nil, nonce, data, []byte("castlekeep-backup:"+k.ID))
	if err != nil {
		return p, errWrongPassword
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

// ------------------------------------------------------------------ messages

type BackupPutReq struct {
	ID, Token   string
	New         bool  // the first copy under this id: refused if the id is taken
	Seq         int64 // refused unless above the kept copy's
	Nonce, Data []byte
	Known       int64  `json:",omitempty"` // the newest number this wallet knows of
	Run         string `json:",omitempty"` // where the wallet's file is kept ("" an older wallet, which doesn't say)
}
type BackupPutResp struct{ Seq int64 }
type BackupGetReq struct{ ID, Token string }
type BackupGetResp struct {
	Seq, PrevSeq        int64
	Nonce, Data         []byte
	PrevNonce, PrevData []byte `json:",omitempty"`
	Run                 string `json:",omitempty"` // which wallet sent the newest copy (wBackup.run)
}
type BackupDelReq struct{ ID, Token string }

// ------------------------------------------------------------------ the watchtower's side

// nonceMost is the longest nonce that's kept (a wallet's has 12 bytes).
const nonceMost = 32

// backupRec is one backup the watchtower keeps (saved in its file).
type backupRec struct {
	TokenHash           string
	Seq, PrevSeq        int64
	Nonce, Data         []byte
	PrevNonce, PrevData []byte `json:",omitempty"`
	At                  string // when the newest copy arrived (for the operator)
	Run                 string `json:",omitempty"` // where the newest copy came from

	touched bool // asked for since the last save (Tower.record)
}

// same is accountRec.same for a backup.
func (a *backupRec) same(b *backupRec) bool {
	return a.TokenHash == b.TokenHash && a.Seq == b.Seq && a.PrevSeq == b.PrevSeq && a.At == b.At && a.Run == b.Run &&
		sameSlice(a.Nonce, b.Nonce) && sameSlice(a.Data, b.Data) && sameSlice(a.PrevNonce, b.PrevNonce) && sameSlice(a.PrevData, b.PrevData)
}

func backupIDOK(id, token string) bool {
	if len(id) != 64 || len(token) != 64 {
		return false
	}
	_, e1 := hex.DecodeString(id)
	_, e2 := hex.DecodeString(token)
	return e1 == nil && e2 == nil
}

// backup finds a backup and checks its token (t.mu held). nil, nil: none.
func (t *Tower) backup(id, token string) (*backupRec, error) {
	if !backupIDOK(id, token) {
		return nil, userErr("Bad backup id or token.")
	}
	b := t.backups[id]
	if b == nil {
		return nil, nil
	}
	b.touched = true
	if subtle.ConstantTimeCompare([]byte(b.TokenHash), []byte(tokenHash(token))) != 1 {
		if a := t.accountFor(id); a != nil {
			return nil, a.elsewhere(token) // watchtower_accounts.go
		}
		return nil, odd(oddOther, "", userErr("Wrong token for this backup."))
	}
	return b, nil
}

func (t *Tower) backupPut(from string, r BackupPutReq) (BackupPutResp, error) {
	if len(r.Data) == 0 || len(r.Data) > backupMax {
		return BackupPutResp{}, userErr("A backup must be between 1 byte and %s.", sizeText(backupMax))
	}
	if len(r.Nonce) > nonceMost || len(r.Run) > 64 {
		return BackupPutResp{}, userErr("Bad backup.")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil {
		return BackupPutResp{}, err
	}
	switch {
	case b == nil && !r.New:
		return BackupPutResp{}, userErr("This watchtower has no backup under that password any more. Turn backups off and on again.")
	case b != nil && r.New:
		return BackupPutResp{}, userErr("There is already a backup for this wallet's name with that password. If it's yours, restore it from the start screen; otherwise choose another password.")
	case b != nil && (r.Seq <= b.Seq || r.Run != "" && b.Run != "" && r.Run != b.Run && r.Known < b.Seq):
		return BackupPutResp{}, userErr("The watchtower has a newer copy of this backup (from %s UTC), perhaps from this wallet on another device. Use one device at a time.", b.At)
	}
	if err := t.backupRoom(b, len(r.Data)); err != nil {
		return BackupPutResp{}, err
	}
	if b == nil {
		if t.backups == nil {
			t.backups = map[string]*backupRec{}
		}
		if t.shared && t.guard != nil {
			if err := t.guard.newAddress(from, len(t.backups), "backup"); err != nil {
				return BackupPutResp{}, err
			}
		}
		b = &backupRec{TokenHash: tokenHash(r.Token), touched: true}
		t.backups[r.ID] = b
	} else {
		b.PrevSeq, b.PrevNonce, b.PrevData = b.Seq, b.Nonce, b.Data
	}
	b.Seq, b.Nonce, b.Data, b.Run, b.At = r.Seq, r.Nonce, r.Data, r.Run, time.Now().UTC().Format("2006-01-02 15:04")
	t.save()
	return BackupPutResp{Seq: b.Seq}, nil
}

func (t *Tower) backupGet(r BackupGetReq) (BackupGetResp, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil {
		return BackupGetResp{}, err
	}
	if b == nil {
		return BackupGetResp{}, userErr("No backup for that name and password on this server. Check both (the name is the wallet's, not case-sensitive).")
	}
	return BackupGetResp{Seq: b.Seq, PrevSeq: b.PrevSeq, Nonce: b.Nonce, Data: b.Data, PrevNonce: b.PrevNonce, PrevData: b.PrevData, Run: b.Run}, nil
}

func (t *Tower) backupDelete(r BackupDelReq) (empty, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil || b == nil {
		return empty{}, err
	}
	delete(t.backups, r.ID)
	t.save()
	return empty{}, nil
}

// backupHandlers adds the backup endpoints to the watchtower's mux.
func (t *Tower) backupHandlers(m *http.ServeMux) {
	m.HandleFunc("/v1/backup/put", func(w http.ResponseWriter, r *http.Request) {
		from := addrOf(r)
		handle(func(req BackupPutReq) (BackupPutResp, error) { return t.backupPut(from, req) })(w, r)
	})
	m.Handle("/v1/backup/get", handle(t.backupGet))
	m.Handle("/v1/backup/delete", handle(t.backupDelete))
}

// ------------------------------------------------------------------ the wallet's side

// wBackup is the wallet's backup setting and how sending is going.
type wBackup struct {
	url, name string
	user      string // the account it belongs to (watchtower_accounts.go); "" a backup turned on in the wallet
	key       *backupKey
	data      []byte // the newest file not sent yet (nil: nothing waiting)
	sent      []byte // the file last sent
	sending   bool   // a goroutine is sending
	last      time.Time
	err       string
	paused    bool       // the watchtower has a newer copy: wait for the user
	line      sync.Mutex // held while a copy is being sent (taken after w.mu, never before it)
	turn      int        // counts saveSafe's copies (changed with w.mu and line held)
	twoStep   bool       // an account with two-step sign-in on (watchtower_twostep.go)

	run   string       // where this wallet's file is kept: a new one each time the wallet is opened from a copy
	known atomic.Int64 // the newest copy's number, as far as this wallet knows
	num   int64        // the same, as it's written in the wallet's file (save)
	tried int64        // the last number used (line held)
	ask   bool         // ask the watchtower for its number first: the user says this wallet is the one that counts (line held)
	again bool         // nothing sent yet since the file was opened: a copy numbered higher can be this wallet's own (line held)
}

type wBackupRec struct {
	URL, Name, ID, Token string
	Key                  []byte
	User                 string `json:",omitempty"` // an account's wallet (watchtower_accounts.go)
	TwoStep              bool   `json:",omitempty"` // the account has two-step sign-in on (watchtower_twostep.go)
	Run                  string `json:",omitempty"`
	Num                  int64  `json:",omitempty"` // the newest copy the wallet knew of when this file was saved
}

func newRun() string { return newToken()[:16] }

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
	case w.backup != nil:
		return w.backup.url
	case w.tower != "":
		return w.tower
	case w.server != "":
		_, _, t := serverURLs(w.server)
		return t
	}
	return ""
}

func backupCall(url, path string, req, resp any) error {
	return callAs("the watchtower", towerClient, url, path, req, resp)
}

// BackupOn starts keeping an encrypted backup of the wallet on the
// watchtower, under the wallet's name and password. It sends the first copy
// before it returns.
func (w *Wallet) BackupOn(password string) error {
	w.mu.Lock()
	url, name, on := w.backupURL(), w.Name, w.backup != nil
	w.mu.Unlock()
	if on {
		return userErr("Backups are already on. Use Change password to change it.")
	}
	if w.AccountUser() != "" {
		return userErr("This wallet belongs to an account, which the server keeps already.")
	}
	if url == "" {
		return userErr("There's no watchtower to keep a backup: this wallet doesn't use one.")
	}
	if name == "" {
		return userErr("This wallet has no name, which a backup needs.")
	}
	k, err := newBackupKey(name, password)
	if err != nil {
		return err
	}
	b := &wBackup{url: url, name: name, key: k, run: newRun()}
	if err := w.backupFirst(b); err != nil {
		return err
	}
	w.mu.Lock()
	w.backup = b
	w.save()
	w.mu.Unlock()
	return nil
}

// backupFirst sends the first copy under a new key. The copy already has
// the new backup setting in it, so a wallet restored from it carries on
// backing up.
func (w *Wallet) backupFirst(b *wBackup) error {
	w.mu.Lock()
	rec := w.record()
	rec.Backup = b.record()
	data, err := json.MarshalIndent(rec, "", " ")
	w.mu.Unlock()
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
		var r BackupGetResp
		if backupCall(b.url, "/v1/backup/get", BackupGetReq{b.key.ID, b.key.Token}, &r) == nil {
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
		var r BackupGetResp
		if err := backupCall(b.url, "/v1/backup/get", BackupGetReq{b.key.ID, b.key.Token}, &r); err == nil {
			b.known.Store(max(b.known.Load(), r.Seq))
			b.ask = false
		}
	}
	now, known := backupClock(), b.known.Load()
	b.tried = max(now.UnixMilli(), known+1, b.tried+1)
	nonce, locked, err := b.key.lock(backupPayload{"wallet-backup", b.name, now.UTC().Format(time.RFC3339), data})
	if err != nil {
		return err
	}
	var r BackupPutResp
	if err := backupCall(b.url, "/v1/backup/put", BackupPutReq{ID: b.key.ID, Token: b.key.Token, New: first, Seq: b.tried, Nonce: nonce, Data: locked,
		Known: known, Run: b.run}, &r); err != nil {
		return err
	}
	b.known.Store(b.tried)
	return nil
}

// BackupChange moves the backup under a new password: a first copy under the
// new one, then the old one deleted.
func (w *Wallet) BackupChange(password string) error {
	w.mu.Lock()
	old := w.backup
	w.mu.Unlock()
	if old == nil {
		return userErr("Backups are off.")
	}
	if old.user != "" {
		return userErr("This wallet belongs to an account: change the account's password instead.")
	}
	k, err := newBackupKey(old.name, password)
	if err != nil {
		return err
	}
	if k.ID == old.key.ID {
		return userErr("That's the password already in use.")
	}
	b := &wBackup{url: old.url, name: old.name, key: k, run: newRun()}
	if err := w.backupFirst(b); err != nil {
		return err
	}
	w.mu.Lock()
	w.backup = b
	w.save()
	w.mu.Unlock()
	if err := backupCall(old.url, "/v1/backup/delete", BackupDelReq{old.key.ID, old.key.Token}, nil); err != nil {
		return userErr("The backup is under the new password, but the old copy couldn't be deleted (%v). It stays on the watchtower under the old password.", err)
	}
	return nil
}

// BackupOff deletes the backup from the watchtower and stops sending copies.
func (w *Wallet) BackupOff() error {
	w.mu.Lock()
	b := w.backup
	w.mu.Unlock()
	if b == nil {
		return nil
	}
	if b.user != "" {
		return userErr("This wallet belongs to an account, which the server always keeps. Sign out instead.")
	}
	if err := backupCall(b.url, "/v1/backup/delete", BackupDelReq{b.key.ID, b.key.Token}, nil); err != nil {
		return userErr("Couldn't reach the watchtower to delete the backup (%v). Backups stay on; try again.", err)
	}
	w.mu.Lock()
	if w.backup == b {
		w.backup = nil
		w.save()
	}
	w.mu.Unlock()
	return nil
}

// BackupAt makes the backup go to the watchtower at url from now on. The
// browser wallet calls it with the watchtower of the server the page came
// from, which is where the backup was restored from (the same server may be
// reached under another address, and a page may only call its own).
func (w *Wallet) BackupAt(url string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b := w.backup; b != nil && url != "" && b.url != url {
		b.url, b.err = url, ""
		w.save()
	}
}

// BackupResume sends again after the watchtower said it had a newer copy.
func (w *Wallet) BackupResume() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b := w.backup; b != nil && b.paused {
		b.paused, b.err = false, ""
		b.line.Lock()
		b.ask = true
		b.line.Unlock()
		if b.data == nil {
			b.data, b.sent = w.lastSaved, nil
		}
		w.backupKick()
	}
}

// Backup reports the backup's state for the page.
func (w *Wallet) Backup() BackupView {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := BackupView{Available: w.backupURL() != "", Name: w.Name}
	if b := w.backup; b != nil {
		v.On, v.Name, v.Err, v.Waiting = true, b.name, b.err, b.data != nil
		if !b.last.IsZero() {
			v.Last = b.last.Local().Format("2 Jan 15:04:05")
		}
	}
	return v
}

// backupSaved is called after the wallet's file changed (w.mu held).
func (w *Wallet) backupSaved(data []byte) {
	if b := w.backup; b != nil && !b.paused && !bytes.Equal(data, b.sent) {
		b.data = data
		w.backupKick()
	}
}

// backupKick starts the sender if it isn't running (w.mu held).
func (w *Wallet) backupKick() {
	b := w.backup
	if b == nil || b.sending || b.data == nil {
		return
	}
	b.sending = true
	go w.backupSend(b)
}

// backupSend sends the newest file, then any that came while it was sending,
// waiting backupWait first (so a burst of changes is one copy) and keeping
// backupEvery between copies.
func (w *Wallet) backupSend(b *wBackup) {
	time.Sleep(backupWait)
	for {
		w.mu.Lock()
		if w.backup != b || b.paused || b.data == nil {
			b.sending = false
			w.mu.Unlock()
			return
		}
		data, turn := b.data, b.turn
		b.data = nil
		w.mu.Unlock()

		var err error
		b.line.Lock()
		old := turn != b.turn // saveSafe sent a newer one meanwhile (wallet_catchup.go)
		if !old {
			err = b.put(data, false)
		}
		b.line.Unlock()
		w.mu.Lock()
		wait := backupEvery
		if old {
			wait = 0
		} else if err != nil {
			b.failed(err)
			if b.data == nil {
				b.data = data // send it again
			}
			wait = backupRetry
		} else {
			b.last, b.err, b.sent = time.Now(), "", data
		}
		w.mu.Unlock()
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

func (b *wBackup) record() *wBackupRec {
	return &wBackupRec{URL: b.url, Name: b.name, ID: b.key.ID, Token: b.key.Token, Key: b.key.enc, User: b.user, TwoStep: b.twoStep, Run: b.run, Num: b.num}
}

func (r *wBackupRec) load() *wBackup {
	if r == nil || len(r.Key) != 32 || !backupIDOK(r.ID, r.Token) {
		return nil
	}
	b := &wBackup{url: r.URL, name: r.Name, user: r.User, twoStep: r.TwoStep, key: &backupKey{enc: r.Key, ID: r.ID, Token: r.Token}, run: r.Run, num: r.Num, again: r.Run != ""}
	if b.run == "" {
		b.run = newRun()
	}
	b.known.Store(b.num)
	return b
}

// backupIn is the backup setting in a wallet's file, or nil.
func backupIn(file []byte) *wBackupRec {
	var s struct{ Backup *wBackupRec }
	if json.Unmarshal(file, &s) != nil {
		return nil
	}
	return s.Backup
}

// openedFrom notes in a wallet's file that it's opened from the copy with
// this number, in a new place (num 0: from a file, whose number stays).
func openedFrom(file []byte, num int64) ([]byte, error) {
	b := backupIn(file)
	if b == nil {
		return file, nil
	}
	if b.Run = ""; num != 0 {
		b.Num = num
	}
	return withBackup(file, b)
}

func withBackup(file []byte, b *wBackupRec) ([]byte, error) {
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
	k, err := newBackupKey(name, password)
	if err != nil {
		return nil, "", err
	}
	var r BackupGetResp
	if err := backupCall(towerURL, "/v1/backup/get", BackupGetReq{k.ID, k.Token}, &r); err != nil {
		return nil, "", err
	}
	p, err := k.unlock(r.Nonce, r.Data)
	if err != nil && len(r.PrevData) > 0 {
		p, err = k.unlock(r.PrevNonce, r.PrevData)
	}
	if err != nil {
		return nil, "", userErr("The backup couldn't be opened: %v", err)
	}
	if wallet, err = openedFrom(p.Wallet, r.Seq); err != nil {
		return nil, "", userErr("The backup doesn't hold a wallet file.")
	}
	if t, err := time.Parse(time.RFC3339, p.Saved); err == nil {
		saved = t.Local().Format("2 Jan 2006 15:04")
	}
	return wallet, saved, nil
}

// backupAPI is the page's /api/backup: GET for the state, POST to change it
// ({"op": "on" | "change" | "off" | "resume", "password": ...}).
func backupAPI(w *Wallet) http.HandlerFunc {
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
				err = userErr("Unknown backup action.")
			}
			if err != nil {
				msg := err.Error()
				if !errors.Is(err, errUser) {
					msg = "Something went wrong: " + msg
				}
				writeJSON(rw, map[string]any{"error": msg, "backup": w.Backup()})
				return
			}
		}
		writeJSON(rw, map[string]any{"backup": w.Backup()})
	}
}
