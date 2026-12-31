package door

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

type ApiErr struct{ Error string }

// bodyMost is the largest request a program reads: room for a wallet's backup
// (BackupMax, in base64). The exchange has its own, lower limit (door/limits.go).
const bodyMost = 3 << 20

// Handle wraps fn as a JSON POST endpoint. Errors made with UserErr are
// shown to the other side as they are.
func Handle[Req, Resp any](fn func(Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// (The whole request must be good, up to its end: authedH reads it the
		// same way, and may not have checked what only this finds in it.)
		var req Req
		body, err := io.ReadAll(io.LimitReader(r.Body, bodyMost))
		if err == nil {
			err = json.Unmarshal(body, &req)
		}
		if err != nil {
			WriteErr(w, http.StatusBadRequest, "Bad request: "+err.Error())
			return
		}
		resp, err := fn(req)
		JSONHead(w)
		if err != nil {
			code := http.StatusBadRequest
			NoteOdd(w, err)          // door/odd.go
			if basics.IsLimit(err) { // door/limits.go
				code = http.StatusTooManyRequests
			} else if down := basics.DownErr(""); errors.As(err, &down) { // nodes/look_ahead.go
				code = http.StatusInternalServerError
			}
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(ApiErr{err.Error()})
			return
		}
		json.NewEncoder(w).Encode(resp)
	}
}

var HttpClient = &http.Client{Timeout: 30 * time.Second}

// Asker sends a request: an *http.Client, or a program in this one (insideOf,
// app_rob.go).
type Asker interface {
	Do(*http.Request) (*http.Response, error)
}

// Call posts req to the exchange and decodes the answer into resp.
func Call(base, path string, req, resp any) error {
	return CallAs("the exchange", HttpClient, base, path, req, resp)
}

// CallAs is call for any of the programs; who names it in error messages.
func CallAs(who string, client Asker, base, path string, req, resp any) error {
	return CallHeaders(who, client, base, path, req, resp, nil)
}

// CallHeaders is CallAs with extra headers made from the request (the
// wallet's signature on a shared exchange, exchange/shared.go).
func CallHeaders(who string, client Asker, base, path string, req, resp any, headers func(path string, body []byte) map[string]string) error {
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	hr, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	if headers != nil {
		for k, v := range headers(path, b) {
			hr.Header.Set(k, v)
		}
	}
	r, err := client.Do(hr)
	if err != nil {
		return basics.Unanswered(basics.UserErr("Couldn't reach %s: %v", who, err))
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		var e ApiErr
		json.NewDecoder(r.Body).Decode(&e)
		if e.Error == "" && r.StatusCode >= http.StatusBadGateway && r.StatusCode <= http.StatusGatewayTimeout {
			// Only the web server in front of it is there (while it's being updated, say).
			return basics.Answered(r.StatusCode, basics.UserErr("Couldn't reach %s: %s", who, r.Status))
		}
		if e.Error == "" {
			e.Error = r.Status
		}
		return basics.Answered(r.StatusCode, basics.UserErr("%s said: %s", strings.ToUpper(who[:1])+who[1:], e.Error))
	}
	if resp == nil {
		return nil
	}
	if err := json.NewDecoder(r.Body).Decode(resp); err != nil {
		return basics.Unanswered(fmt.Errorf("couldn't read %s's answer: %w", who, err))
	}
	return nil
}

// AskExchanges asks the chains program for the list, with each exchange's
// address as this wallet reaches it: on a server (or in a page) at the same
// address as the chains, else directly.
func AskExchanges(chains string) func() ([]talk.ExchangeEntry, error) {
	return func() ([]talk.ExchangeEntry, error) {
		var out []talk.ExchangeEntry
		err := CallAs("the chains", TowerClient, chains, "/exchanges", talk.Empty{}, &out)
		return out, err
	}
}

// TowerClient has a shorter timeout than the exchange's: the wallet waits for
// the watchtower while it holds its lock.
var TowerClient = &http.Client{Timeout: 10 * time.Second}
