package watchtower

import (
	"fmt"

	"castlekeep-console/door"
	"castlekeep-console/talk"
)

func (t *Tower) newLink(talk.Empty) (door.NewLinkResp, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	r, err := door.NewLink(t.IsShared, &t.AdminToken, func() string { t.Save(); return t.SaveErr })
	if err == nil {
		fmt.Println("The watchtower's page has a new link, and the old one stopped working. Its address ends in  ?token=" + r.Token)
	}
	return r, err
}
