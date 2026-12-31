//go:build !js

package health

// Sending a message to the operator (health/tell.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// tellClient only talks to addresses on the internet (tellIP), checked at the
// moment it connects, and doesn't follow an answer that sends it elsewhere.
var tellClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(addr)
		if ip := net.ParseIP(host); err != nil || ip == nil || !tellIP(ip) {
			return errors.New("that name leads inside a computer or a private network")
		}
		return nil
	}}).DialContext},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// TellPost sends text: as ntfy takes it (plain text, with a title), or as a
// Discord or Slack webhook does.
func TellPost(to, title, text string) error {
	u, err := url.Parse(to)
	if err != nil {
		return errors.New("the address can't be read")
	}
	body, kind := []byte(text), "text/plain; charset=utf-8"
	field := map[string]string{"discord.com": "content", "discordapp.com": "content", "hooks.slack.com": "text"}[strings.ToLower(u.Hostname())]
	if field != "" {
		body, _ = json.Marshal(map[string]string{field: title + ": " + text})
		kind = "application/json"
	}
	req, err := http.NewRequest(http.MethodPost, to, bytes.NewReader(body))
	if err != nil {
		return errors.New("the address can't be read")
	}
	req.Header.Set("Content-Type", kind)
	req.Header.Set("User-Agent", "castlekeep")
	if field == "" {
		req.Header.Set("Title", title)
	}
	resp, err := tellClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // (its text holds the address, which is secret)
			err = ue.Err
		}
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s answered %d", u.Hostname(), resp.StatusCode)
	}
	return nil
}
