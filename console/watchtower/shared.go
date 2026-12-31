package watchtower

import (
	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
)

// Shared puts the watchtower in shared mode: its page (which lists every
// wallet it watches) needs the admin token. Call it after Load.
func (t *Tower) Shared() string {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.IsShared = true
	if t.guard == nil {
		t.guard = door.NewGuard(door.DefaultLimits())
	}
	if t.AdminToken == "" {
		t.AdminToken = basics.NewToken()
		t.Save()
	}
	return t.AdminToken
}

func (t *Tower) adminOK(r *http.Request) bool {
	t.Mu.Lock()
	shared, tok := t.IsShared, t.AdminToken
	t.Mu.Unlock()
	return !shared || door.IsAdmin(r, tok)
}
