package door

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"strconv"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"

	"github.com/btcsuite/btcd/btcec/v2"
)

const (
	HdrAccount = "X-Castlekeep-Account"
	HdrKey     = "X-Castlekeep-Key"
	HdrTime    = "X-Castlekeep-Time"
	HdrSig     = "X-Castlekeep-Sig"
	HdrNonce   = "X-Castlekeep-Nonce"
	HdrAdmin   = "X-Castlekeep-Admin"

	RequestWindow = 300 // seconds either side of the exchange's clock a signed request is good for
)

// RequestDigest is what a wallet signs: the path, the time, a random value
// (so two identical requests in the same second still differ) and the body.
func RequestDigest(path, ts, nonce string, body []byte) []byte {
	bh := sha256.Sum256(body)
	h := sha256.Sum256([]byte("castlekeep-request-v1\n" + path + "\n" + ts + "\n" + nonce + "\n" + hex.EncodeToString(bh[:])))
	return h[:]
}

// SignedHeaders signs one request with an account key (the wallet's side).
func SignedHeaders(account string, key *btcec.PrivateKey) func(path string, body []byte) map[string]string {
	return func(path string, body []byte) map[string]string {
		ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), basics.NewToken()
		sig := basics.KeySign(key, RequestDigest(path, ts, nonce, body))
		if sig == nil {
			return nil
		}
		return map[string]string{HdrAccount: account, HdrKey: hex.EncodeToString(basics.Xonly(key)), HdrTime: ts,
			HdrNonce: nonce, HdrSig: hex.EncodeToString(sig)}
	}
}

// ValidAccount: letters, digits, - and _ only, as wallets make them (name-1a2b3c4d).
func ValidAccount(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func WriteErr(w http.ResponseWriter, code int, msg string) {
	JSONHead(w)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(ApiErr{msg})
}

// AdminOnly lets through only the operator (adminOK).
func AdminOnly(ok func(*http.Request) bool, h http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !ok(r) {
			kind := OddNoLink // door/odd.go
			if r.Header.Get(HdrAdmin) != "" {
				kind = OddWrongLink
			}
			err := Odd(kind, "", basics.UserErr("Only the operator can do this on a shared server (it needs the admin token)."))
			NoteOdd(w, err)
			WriteErr(w, http.StatusForbidden, err.Error())
			return
		}
		h.ServeHTTP(w, r)
	}
}

var GatewayClient = &http.Client{Timeout: 30 * time.Second}

// LocalOnly answers only programs on this computer that came straight here,
// not through a web server in front (which adds X-Forwarded-For).
func LocalOnly(on bool, h http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if on && (r.Header.Get("X-Forwarded-For") != "" || !IsLoopback(r.RemoteAddr)) {
			WriteErr(w, http.StatusForbidden, "That's only for programs on the server itself.")
			return
		}
		h.ServeHTTP(w, r)
	}
}

func IsLoopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsAdmin: the request carries the operator's token.
func IsAdmin(r *http.Request, token string) bool {
	return token != "" && basics.SameSecret(token, r.Header.Get(HdrAdmin))
}
