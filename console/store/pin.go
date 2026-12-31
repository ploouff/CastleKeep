package store

// PinSeal is what a file sealed with a PIN has besides the seal itself: whose
// it is, so the start screen can list it, and its key locked with the
// account's wallet key.
type PinSeal struct {
	Name  string `json:"name,omitempty"`
	User  string `json:"user,omitempty"` // the account it belongs to
	Spare []byte `json:"spare,omitempty"`
}
