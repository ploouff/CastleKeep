//go:build js

// Package nethttp stands in for Go's net/http in the browser wallet (other.go
// says why). It has just what the wallet uses there: requests that the
// browser sends (fetch), and enough of a server to answer the page's own
// /api/... calls, which never leave the page. The parts that only the programs
// on a computer use are here by name, so that their code still compiles; they
// answer that they don't work in a browser.
package nethttp

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"syscall/js"
	"time"
)

const (
	MethodGet  = "GET"
	MethodPost = "POST"

	StatusOK                    = 200
	StatusNotModified           = 304
	StatusBadRequest            = 400
	StatusForbidden             = 403
	StatusNotFound              = 404
	StatusMethodNotAllowed      = 405
	StatusRequestEntityTooLarge = 413
	StatusTooManyRequests       = 429
	StatusInternalServerError   = 500
	StatusBadGateway            = 502
	StatusServiceUnavailable    = 503
	StatusGatewayTimeout        = 504
)

var errNotHere = errors.New("that doesn't work in a browser")

// ------------------------------------------------------------------ messages

// Header holds a message's header lines, by their usual spelling.
type Header map[string][]string

// spelled is a header's name the usual way: Content-Type.
func spelled(k string) string {
	b := []byte(strings.ToLower(k))
	for i, c := range b {
		if c >= 'a' && c <= 'z' && (i == 0 || b[i-1] == '-') {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func (h Header) Set(k, v string)          { h[spelled(k)] = []string{v} }
func (h Header) Add(k, v string)          { h[spelled(k)] = append(h[spelled(k)], v) }
func (h Header) Del(k string)             { delete(h, spelled(k)) }
func (h Header) Values(k string) []string { return h[spelled(k)] }
func (h Header) Get(k string) string {
	if v := h[spelled(k)]; len(v) > 0 {
		return v[0]
	}
	return ""
}

type Request struct {
	Method           string
	URL              *url.URL
	Header           Header
	Body             io.ReadCloser
	Host, RemoteAddr string
}

func (r *Request) Context() context.Context { return context.Background() }

func (r *Request) SetBasicAuth(user, pass string) {
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
}

func NewRequest(method, address string, body io.Reader) (*Request, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if body == nil {
		body = strings.NewReader("")
	}
	rc, ok := body.(io.ReadCloser)
	if !ok {
		rc = io.NopCloser(body)
	}
	return &Request{Method: method, URL: u, Header: Header{}, Body: rc, Host: u.Host}, nil
}

type Response struct {
	Status     string // "200 OK"
	StatusCode int
	Header     Header
	Body       io.ReadCloser
}

// ------------------------------------------------------------------ asking

// Client sends requests with the browser's fetch. Timeout covers all of it,
// the answer's body too (0 = none).
type Client struct{ Timeout time.Duration }

func Post(address, kind string, body io.Reader) (*Response, error) {
	return (&Client{}).Post(address, kind, body)
}

func (c *Client) Post(address, kind string, body io.Reader) (*Response, error) {
	r, err := NewRequest(MethodPost, address, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", kind)
	return c.Do(r)
}

func (c *Client) Do(r *Request) (*Response, error) {
	resp, err := c.fetch(r)
	if err != nil {
		op := r.Method[:1] + strings.ToLower(r.Method[1:])
		return nil, &url.Error{Op: op, URL: r.URL.Redacted(), Err: err}
	}
	return resp, nil
}

func (c *Client) fetch(r *Request) (*Response, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	object := js.Global().Get("Object")
	opt, headers := object.New(), js.Global().Get("Headers").New()
	for k, vs := range r.Header {
		for _, v := range vs {
			headers.Call("append", k, v)
		}
	}
	opt.Set("method", r.Method)
	opt.Set("headers", headers)
	if len(body) > 0 {
		b := js.Global().Get("Uint8Array").New(len(body))
		js.CopyBytesToJS(b, body)
		opt.Set("body", b)
	}
	ctl := js.Global().Get("AbortController").New()
	opt.Set("signal", ctl.Get("signal"))
	var late <-chan time.Time
	if c.Timeout > 0 {
		t := time.NewTimer(c.Timeout)
		defer t.Stop()
		late = t.C
	}
	// wait answers what a promise comes to.
	wait := func(p js.Value) (js.Value, error) {
		type answer struct {
			v   js.Value
			err error
		}
		got := make(chan answer, 1) // (one of the two is called, once)
		yes := js.FuncOf(func(_ js.Value, a []js.Value) any {
			got <- answer{v: a[0]}
			return nil
		})
		no := js.FuncOf(func(_ js.Value, a []js.Value) any {
			why := "the browser couldn't send it"
			if len(a) > 0 && a[0].Type() == js.TypeObject {
				if m := a[0].Get("message"); m.Type() == js.TypeString && m.String() != "" {
					why = m.String()
				}
				// Node says what happened one step down.
				if in := a[0].Get("cause"); in.Type() == js.TypeObject && in.Get("message").Type() == js.TypeString {
					why += ": " + in.Get("message").String()
				}
			}
			got <- answer{err: errors.New(why)}
			return nil
		})
		defer yes.Release()
		defer no.Release()
		p.Call("then", yes, no)
		select {
		case a := <-got:
			return a.v, a.err
		case <-late:
			ctl.Call("abort")
			<-got // (it's refused now)
			return js.Value{}, errors.New("no answer in time")
		}
	}
	v, err := wait(js.Global().Call("fetch", r.URL.String(), opt))
	if err != nil {
		return nil, err
	}
	out := &Response{StatusCode: v.Get("status").Int(), Header: Header{}}
	out.Status = strings.TrimSpace(strconv.Itoa(out.StatusCode) + " " + v.Get("statusText").String())
	for it := v.Get("headers").Call("entries"); ; {
		n := it.Call("next")
		if n.Get("done").Bool() {
			break
		}
		out.Header.Add(n.Get("value").Index(0).String(), n.Get("value").Index(1).String())
	}
	buf, err := wait(v.Call("arrayBuffer"))
	if err != nil {
		return nil, err
	}
	raw := js.Global().Get("Uint8Array").New(buf)
	data := make([]byte, raw.Get("length").Int())
	js.CopyBytesToGo(data, raw)
	out.Body = io.NopCloser(strings.NewReader(string(data)))
	return out, nil
}

// ------------------------------------------------------------------ answering

type ResponseWriter interface {
	Header() Header
	Write([]byte) (int, error)
	WriteHeader(code int)
}

type Handler interface {
	ServeHTTP(ResponseWriter, *Request)
}

type HandlerFunc func(ResponseWriter, *Request)

func (f HandlerFunc) ServeHTTP(w ResponseWriter, r *Request) { f(w, r) }

func Error(w ResponseWriter, why string, code int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	io.WriteString(w, why+"\n")
}

func NotFound(w ResponseWriter, r *Request) { Error(w, "404 page not found", StatusNotFound) }

// ServeMux picks a handler by a request's path: the longest pattern that's
// the path itself, or, if it ends in a slash, the path's beginning.
type ServeMux struct{ at map[string]Handler }

func NewServeMux() *ServeMux { return &ServeMux{at: map[string]Handler{}} }

func (m *ServeMux) Handle(pattern string, h Handler) { m.at[pattern] = h }

func (m *ServeMux) HandleFunc(pattern string, f func(ResponseWriter, *Request)) {
	m.at[pattern] = HandlerFunc(f)
}

func (m *ServeMux) ServeHTTP(w ResponseWriter, r *Request) {
	h, best := m.at[r.URL.Path], ""
	if h == nil {
		for p, ph := range m.at {
			if strings.HasSuffix(p, "/") && strings.HasPrefix(r.URL.Path, p) && len(p) > len(best) {
				h, best = ph, p
			}
		}
	}
	if h == nil {
		NotFound(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

var errTooLarge = errors.New("http: request body too large")

type atMost struct {
	io.ReadCloser
	left int64
}

func (a *atMost) Read(p []byte) (int, error) {
	if int64(len(p)) > a.left+1 {
		p = p[:a.left+1]
	}
	n, err := a.ReadCloser.Read(p)
	if a.left -= int64(n); a.left < 0 {
		return n + int(a.left), errTooLarge
	}
	return n, err
}

// MaxBytesReader reads r up to n bytes.
func MaxBytesReader(_ ResponseWriter, r io.ReadCloser, n int64) io.ReadCloser { return &atMost{r, n} }

// ------------------------------------------------------------------ not in a browser

type Server struct {
	Addr                                                      string
	Handler                                                   Handler
	ReadTimeout, ReadHeaderTimeout, WriteTimeout, IdleTimeout time.Duration
	MaxHeaderBytes                                            int
}

func (*Server) Serve(any) error                { return errNotHere }
func (*Server) Close() error                   { return nil }
func (*Server) Shutdown(context.Context) error { return nil }

func Serve(any, Handler) error { return errNotHere }

func StripPrefix(_ string, h Handler) Handler { return h }

func ServeContent(w ResponseWriter, r *Request, _ string, _ time.Time, _ io.ReadSeeker) {
	Error(w, errNotHere.Error(), StatusNotFound)
}
