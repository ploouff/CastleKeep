package talk

import (
	"encoding/hex"
	"time"
)

// PayCard is what others pay an account with.
type PayCard struct {
	User  string            // as typed at sign-up
	Key   string            // signs it: x-only, hex; the same for as long as the wallet is
	Addrs map[string]string // chain -> address
	At    int64             // when it was made (Unix seconds)
	Sig   string
}

// AcctCardReq puts a card on the server, or takes it away (Card nil).
type AcctCardReq struct {
	User, Session string
	Card          *PayCard
}

// AcctFindReq asks for Who's card. Only for accounts that are signed in.
type AcctFindReq struct{ User, Session, Who string }
type AcctFindResp struct{ Card *PayCard }

const PayTextMost = 80 // letters in what a payment is for

const NotesMost = 50 // notes the watchtower keeps for an account until its wallet collects them

const NotesFrom = 10 // of those, from one payer

// PayNote says who a payment is from, and what it's for.
type PayNote struct {
	ID    int64  `json:",omitempty"` // counts up per account
	From  string `json:",omitempty"` // filled in by the watchtower: the account that is signed in
	Chain string
	Tx    string
	Text  string `json:",omitempty"`
	At    int64  `json:",omitempty"` // when the watchtower got it

	Next time.Time `json:"-"` // when the wallet looks for it again
}

// AcctPaidReq leaves a note for a friend. AcctInboxReq collects the account's
// own; Got is the last one its wallet has saved, which can go.
type AcctPaidReq struct {
	User, Session, To string
	Note              PayNote
}
type AcctInboxReq struct {
	User, Session string
	Got           int64
}
type AcctInboxResp struct{ Notes []PayNote }

type AcctCheckReq struct{ User string }
type AcctCheckResp struct{ Free bool }

type AcctNewReq struct {
	User         string
	Auth, Rec    string // from the password and from the recovery code
	WrapP, WrapR []byte // the wallet key, locked with each
	Backup       string // the id its copies are kept under (64 hex digits, chosen by the wallet)
	Seq          int64  // the first copy of the wallet: its number (UnixMilli) and the copy
	Nonce, Data  []byte
	Device       string // a few words about the device, for "signed in elsewhere"
}
type AcctNewResp struct{ Session string }

// AcctSignInReq signs in with the password's Auth, or the recovery code's
// (Rec). With two-step sign-in on, the password needs Code too (watchtower/twostep.go).
type AcctSignInReq struct {
	User, Auth, Rec, Device string
	Code                    string `json:",omitempty"`
}
type AcctSignInResp struct {
	User             string // as typed at sign-up
	Session, Backup  string
	Wrap             []byte // the wallet key, locked with what was signed in with
	Copy             BackupGetResp
	Elsewhere, Since string `json:",omitempty"` // the device this signed out, and since when it was signed in
	TwoStep          bool   `json:",omitempty"` // two-step sign-in is on
	TwoStepOff       bool   `json:",omitempty"` // the recovery code turned it off
}
type AcctSessionReq struct{ User, Session string }
type AcctSessionResp struct {
	OK               bool
	Elsewhere, Since string `json:",omitempty"` // the device signed in now, for the one it signed out ("" = nowhere, or it doesn't say)
	TwoStep          bool   `json:",omitempty"`
}

// AcctChangeReq changes the password and/or the recovery code. It needs the
// session and the current password's Auth, or the recovery code's (Rec).
type AcctChangeReq struct {
	User, Session, Auth, Rec string
	NewAuth                  string `json:",omitempty"`
	NewWrapP                 []byte `json:",omitempty"`
	NewRec                   string `json:",omitempty"`
	NewWrapR                 []byte `json:",omitempty"`
}
type AcctSignOutReq struct{ User, Session string }

// AcctDeleteReq deletes the account and the watchtower's copy of its wallet.
// It needs what signing in needs, from the signed-in device.
type AcctDeleteReq struct {
	User, Session, Auth string
	Code                string `json:",omitempty"` // two-step sign-in's
}

// NotIn is what a session that isn't signed in is told.
const NotIn = "This page isn't signed in to %s any more. Sign in again to use it here."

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

func BackupIDOK(id, token string) bool {
	if len(id) != 64 || len(token) != 64 {
		return false
	}
	_, e1 := hex.DecodeString(id)
	_, e2 := hex.DecodeString(token)
	return e1 == nil && e2 == nil
}

const TwoStepKeyLen = 20 // bytes of key (160 bits, as RFC 4226 suggests)

// AcctTwoStepReq turns two-step sign-in on (Op "on", with the key and a code
// made from it) or off (Op "off"). Both need the session and the password.
type AcctTwoStepReq struct {
	User, Session, Auth, Op string
	Key                     []byte `json:",omitempty"`
	Code                    string `json:",omitempty"`
}
type AcctTwoStepResp struct{ On bool }
