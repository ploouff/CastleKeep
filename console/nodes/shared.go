package nodes

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

// gatewayMethods are the only node calls the gateway passes on: what the
// exchange, wallets and watchtower use to read the chain and send
// transactions. Nothing that changes the node, its wallet or its peers.
var gatewayMethods = map[string]bool{
	"getblockcount": true, "getblockhash": true, "getrawtransaction": true, "gettxout": true,
	"getrawmempool": true, "estimatefee": true, "searchrawtransactions": true, "sendrawtransaction": true,
	"getinfo": true, // the node client asks for the version before sending a transaction
}

// RPCGateway passes allowed JSON-RPC calls on to a node (addr gives its
// host:port), adding the node's password itself. g limits how many calls
// from outside the server reach the node at once (nil: no limit). Several
// questions may come in one request: see nodes/btc_keep.go.
func RPCGateway(addr func() string, g *door.Guard) http.HandlerFunc {
	same := &nodeSame{} // nodes/btc_keep.go
	send := func(body []byte) (*http.Response, error) {
		up, err := http.NewRequest(http.MethodPost, "http://"+addr(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		up.SetBasicAuth("castlekeep", "castlekeep")
		up.Header.Set("Content-Type", "application/json")
		return door.GatewayClient.Do(up)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST a JSON-RPC call.", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var call struct {
			Method string `json:"method"`
		}
		several := err == nil && len(body) > 0 && body[0] == '['
		if err != nil || !several && json.Unmarshal(body, &call) != nil {
			http.Error(w, "Send a JSON-RPC call.", http.StatusBadRequest)
			return
		}
		if !several && !gatewayMethods[strings.ToLower(call.Method)] {
			door.NoteOdd(w, door.Odd(door.OddNode, "", basics.ErrUser)) // door/odd.go
			http.Error(w, "The gateway doesn't pass on "+call.Method+".", http.StatusForbidden)
			return
		}
		if door.AddrOf(r) != "" {
			release, ok := g.EnterNode()
			if !ok {
				http.Error(w, "The node is busy. Try again in a moment.", http.StatusServiceUnavailable)
				return
			}
			defer release()
		}
		if several {
			same.batch(w, body, func(n int) bool {
				a := door.AddrOf(r)
				return g == nil || a == "" || g.Addr.AllowN(a, float64(n)/talk.PageReadsPer)
			}, send)
			return
		}
		if strings.EqualFold(call.Method, "sendrawtransaction") {
			defer same.forget() // so that whoever sent it sees it waiting
		}
		resp, err := send(body)
		if err != nil {
			http.Error(w, "The node didn't answer.", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		door.JSONHead(w)
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, io.LimitReader(resp.Body, 64<<20))
	}
}

// GatewayURL is the address a program uses for a chain's node: the gateway on
// the chains program when it is shared, otherwise the node itself.
func GatewayURL(chains string, c ChainStatus) string {
	if c.Shared && c.Gateway != "" {
		return strings.TrimRight(chains, "/") + c.Gateway
	}
	return c.RPC
}
