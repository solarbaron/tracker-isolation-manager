// Package helperclient talks to the privileged helper over its unix socket.
package helperclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

// maxWait is a little longer than the helper's own limit of four minutes, so
// the helper is always the one to give up first. Giving up earlier here would
// leave an action running that nobody is watching.
const maxWait = 4*time.Minute + 30*time.Second

// dialWait is separate from maxWait: a helper that is not there is known within
// moments, and nobody should wait minutes to hear it.
const dialWait = 3 * time.Second

// maxAnswer leaves room for take-downloads: 20 MB of files, which base64 makes a
// third larger. The helper has deleted those files by then, so cutting the
// answer off would lose them.
const maxAnswer = 64 << 20

// ErrUnreachable means that the helper could not be connected to, so the action
// did not start.
var ErrUnreachable = errors.New("the helper is not running")

var actionRe = regexp.MustCompile(`^[a-z][a-z-]{0,40}$`)

type Client struct{ hc *http.Client }

var _ core.Helper = (*Client)(nil)

func New(sock string) *Client {
	return &Client{&http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{Timeout: dialWait}).DialContext(ctx, "unix", sock)
			if err != nil && ctx.Err() == nil {
				err = errors.Join(ErrUnreachable, err)
			}
			return conn, err
		},
		// A kept connection would be dead after a helper restart, and Go does not
		// repeat a POST by itself.
		DisableKeepAlives: true,
	}}}
}

// Call runs one action. A Response with Error set comes back as an error.
func (c *Client) Call(ctx context.Context, action string, req helper.Request) (*helper.Response, error) {
	if !actionRe.MatchString(action) {
		return nil, fmt.Errorf("helper: %q is not an action", action)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://helper/"+action, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(r)
	if errors.Is(err, ErrUnreachable) {
		return nil, ErrUnreachable
	}
	if err != nil {
		return nil, fmt.Errorf("the helper did not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the helper answered %s to %s", resp.Status, action)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("the helper's answer was cut off: %w", err)
	}
	if len(raw) > maxAnswer {
		return nil, errors.New("the helper's answer is too large")
	}
	var out helper.Response
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the helper's answer to %s could not be read", action)
	}
	if out.Error != "" {
		return &out, errors.New(out.Error)
	}
	return &out, nil
}
