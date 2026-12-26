//go:build !js

// Package nethttp is Go's net/http, by its own names. The browser wallet
// (GOOS=js) gets a small one of its own instead (js.go): Go's brings its
// servers, TLS and HTTP/2 along, more than a megabyte to download that a page
// has no use for, since the browser does all that.
package nethttp

import "net/http"

type (
	Client         = http.Client
	Handler        = http.Handler
	HandlerFunc    = http.HandlerFunc
	Header         = http.Header
	Request        = http.Request
	Response       = http.Response
	ResponseWriter = http.ResponseWriter
	ServeMux       = http.ServeMux
	Server         = http.Server
)

const (
	MethodGet  = http.MethodGet
	MethodPost = http.MethodPost

	StatusOK                    = http.StatusOK
	StatusNotModified           = http.StatusNotModified
	StatusBadRequest            = http.StatusBadRequest
	StatusForbidden             = http.StatusForbidden
	StatusNotFound              = http.StatusNotFound
	StatusMethodNotAllowed      = http.StatusMethodNotAllowed
	StatusRequestEntityTooLarge = http.StatusRequestEntityTooLarge
	StatusTooManyRequests       = http.StatusTooManyRequests
	StatusInternalServerError   = http.StatusInternalServerError
	StatusBadGateway            = http.StatusBadGateway
	StatusServiceUnavailable    = http.StatusServiceUnavailable
	StatusGatewayTimeout        = http.StatusGatewayTimeout
)

var (
	Error          = http.Error
	MaxBytesReader = http.MaxBytesReader
	NewRequest     = http.NewRequest
	NewServeMux    = http.NewServeMux
	NotFound       = http.NotFound
	Post           = http.Post
	Serve          = http.Serve
	ServeContent   = http.ServeContent
	StripPrefix    = http.StripPrefix
)
