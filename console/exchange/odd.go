package exchange

import (
	"fmt"

	"castlekeep-console/door"
	"castlekeep-console/talk"
)

func (x *Exchange) newLink(talk.Empty) (door.NewLinkResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	r, err := door.NewLink(x.IsShared, &x.AdminToken, func() string { x.Save(); return x.SaveErr })
	if err == nil {
		fmt.Println("The admin page has a new link, and the old one stopped working. Its address ends in  ?token=" + r.Token)
	}
	return r, err
}
