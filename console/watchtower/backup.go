package watchtower

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

const BackupMax = 2 << 20 // the largest locked copy a watchtower keeps (they're compressed: lock)

// nonceMost is the longest nonce that's kept (a wallet's has 12 bytes).
const nonceMost = 32

// BackupRec is one backup the watchtower keeps (saved in its file).
type BackupRec struct {
	TokenHash           string
	Seq, PrevSeq        int64
	Nonce, Data         []byte
	PrevNonce, PrevData []byte `json:",omitempty"`
	At                  string // when the newest copy arrived (for the operator)
	Run                 string `json:",omitempty"` // where the newest copy came from

	touched bool // asked for since the last save (Tower.record)
}

// same is AccountRec.same for a backup.
func (a *BackupRec) same(b *BackupRec) bool {
	return a.TokenHash == b.TokenHash && a.Seq == b.Seq && a.PrevSeq == b.PrevSeq && a.At == b.At && a.Run == b.Run &&
		sameSlice(a.Nonce, b.Nonce) && sameSlice(a.Data, b.Data) && sameSlice(a.PrevNonce, b.PrevNonce) && sameSlice(a.PrevData, b.PrevData)
}

// backup finds a backup and checks its token (t.mu held). nil, nil: none.
func (t *Tower) backup(id, token string) (*BackupRec, error) {
	if !talk.BackupIDOK(id, token) {
		return nil, basics.UserErr("Bad backup id or token.")
	}
	b := t.Backups[id]
	if b == nil {
		return nil, nil
	}
	b.touched = true
	if !basics.SameSecret(b.TokenHash, TokenHash(token)) {
		if a := t.accountFor(id); a != nil {
			return nil, a.elsewhere(token) // wallet/accounts.go
		}
		return nil, door.Odd(door.OddOther, "", basics.UserErr("Wrong token for this backup."))
	}
	return b, nil
}

func (t *Tower) BackupPut(from string, r talk.BackupPutReq) (talk.BackupPutResp, error) {
	if len(r.Data) == 0 || len(r.Data) > BackupMax {
		return talk.BackupPutResp{}, basics.UserErr("A backup must be between 1 byte and %s.", basics.SizeText(BackupMax))
	}
	if len(r.Nonce) > nonceMost || len(r.Run) > 64 {
		return talk.BackupPutResp{}, basics.UserErr("Bad backup.")
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil {
		return talk.BackupPutResp{}, err
	}
	switch {
	case b == nil && !r.New:
		return talk.BackupPutResp{}, basics.UserErr("This watchtower has no backup under that password any more. Turn backups off and on again.")
	case b != nil && r.New:
		return talk.BackupPutResp{}, basics.UserErr("There is already a backup for this wallet's name with that password. If it's yours, restore it from the start screen; otherwise choose another password.")
	case b != nil && (r.Seq <= b.Seq || r.Run != "" && b.Run != "" && r.Run != b.Run && r.Known < b.Seq):
		return talk.BackupPutResp{}, basics.UserErr("The watchtower has a newer copy of this backup (from %s UTC), perhaps from this wallet on another device. Use one device at a time.", b.At)
	}
	if err := t.backupRoom(b, len(r.Data)); err != nil {
		return talk.BackupPutResp{}, err
	}
	if b == nil {
		if t.Backups == nil {
			t.Backups = map[string]*BackupRec{}
		}
		if t.IsShared && t.guard != nil {
			if err := t.guard.NewAddress(from, len(t.Backups), "backup"); err != nil {
				return talk.BackupPutResp{}, err
			}
		}
		b = &BackupRec{TokenHash: TokenHash(r.Token), touched: true}
		t.Backups[r.ID] = b
	} else {
		b.PrevSeq, b.PrevNonce, b.PrevData = b.Seq, b.Nonce, b.Data
	}
	b.Seq, b.Nonce, b.Data, b.Run, b.At = r.Seq, r.Nonce, r.Data, r.Run, time.Now().UTC().Format("2006-01-02 15:04")
	t.Save()
	return talk.BackupPutResp{Seq: b.Seq}, nil
}

func (t *Tower) BackupGet(r talk.BackupGetReq) (talk.BackupGetResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil {
		return talk.BackupGetResp{}, err
	}
	if b == nil {
		return talk.BackupGetResp{}, basics.UserErr("No backup for that name and password on this server. Check both (the name is the wallet's, not case-sensitive).")
	}
	return talk.BackupGetResp{Seq: b.Seq, PrevSeq: b.PrevSeq, Nonce: b.Nonce, Data: b.Data, PrevNonce: b.PrevNonce, PrevData: b.PrevData, Run: b.Run}, nil
}

func (t *Tower) backupDelete(r talk.BackupDelReq) (talk.Empty, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	b, err := t.backup(r.ID, r.Token)
	if err != nil || b == nil {
		return talk.Empty{}, err
	}
	delete(t.Backups, r.ID)
	t.Save()
	return talk.Empty{}, nil
}

// backupHandlers adds the backup endpoints to the watchtower's mux.
func (t *Tower) backupHandlers(m *http.ServeMux) {
	m.HandleFunc("/v1/backup/put", func(w http.ResponseWriter, r *http.Request) {
		from := door.AddrOf(r)
		door.Handle(func(req talk.BackupPutReq) (talk.BackupPutResp, error) { return t.BackupPut(from, req) })(w, r)
	})
	m.Handle("/v1/backup/get", door.Handle(t.BackupGet))
	m.Handle("/v1/backup/delete", door.Handle(t.backupDelete))
}
