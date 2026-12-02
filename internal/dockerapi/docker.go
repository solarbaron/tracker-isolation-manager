// Package dockerapi is a minimal Docker Engine client over the local socket.
package dockerapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct{ h *http.Client }

func New(sock string) *Client {
	return &Client{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}}
}

type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("docker: %s (%d)", e.Msg, e.Code) }
func NotFound(err error) bool  { var e *Error; return errors.As(err, &e) && e.Code == 404 }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.h.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var m struct{ Message string }
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		if json.Unmarshal(b, &m); m.Message == "" {
			m.Message = strings.TrimSpace(string(b))
		}
		return &Error{resp.StatusCode, m.Message}
	}
	switch o := out.(type) {
	case nil:
		io.Copy(io.Discard, resp.Body)
		return nil
	case *[]byte:
		*o, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return err
	default:
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

type Container struct {
	ID    string `json:"Id"`
	Name  string
	State struct {
		Status    string
		Running   bool
		ExitCode  int
		StartedAt time.Time
	}
	Config          struct{ Labels map[string]string }
	HostConfig      struct{ NetworkMode string }
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
}

func (c *Client) Inspect(ctx context.Context, name string) (*Container, error) {
	var o Container
	err := c.do(ctx, "GET", "/containers/"+url.PathEscape(name)+"/json", nil, &o)
	if err != nil {
		return nil, err
	}
	return &o, nil
}
func (c *Client) Create(ctx context.Context, name string, cfg any) error {
	return c.do(ctx, "POST", "/containers/create?name="+url.QueryEscape(name), cfg, nil)
}
func (c *Client) Start(ctx context.Context, name string) error {
	return c.do(ctx, "POST", "/containers/"+url.PathEscape(name)+"/start", nil, nil)
}
func (c *Client) Stop(ctx context.Context, name string, secs int) error {
	err := c.do(ctx, "POST", fmt.Sprintf("/containers/%s/stop?t=%d", url.PathEscape(name), secs), nil, nil)
	if NotFound(err) {
		return nil
	}
	return err
}
func (c *Client) Remove(ctx context.Context, name string) error {
	err := c.do(ctx, "DELETE", "/containers/"+url.PathEscape(name)+"?force=true&v=false", nil, nil)
	if NotFound(err) {
		return nil
	}
	return err
}
func (c *Client) Wait(ctx context.Context, name string) (int, error) {
	var o struct{ StatusCode int }
	err := c.do(ctx, "POST", "/containers/"+url.PathEscape(name)+"/wait", nil, &o)
	return o.StatusCode, err
}

// Logs returns stdout (and stderr if both is set), with stream headers removed.
func (c *Client) Logs(ctx context.Context, name string, tail int, both bool) (string, error) {
	var b []byte
	stderr := "0"
	if both {
		stderr = "1"
	}
	err := c.do(ctx, "GET", fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=%s&tail=%d", url.PathEscape(name), stderr, tail), nil, &b)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for len(b) >= 8 && b[0] <= 2 && b[1] == 0 {
		n := int(binary.BigEndian.Uint32(b[4:8]))
		if n > len(b)-8 {
			n = len(b) - 8
		}
		out.Write(b[8 : 8+n])
		b = b[8+n:]
	}
	out.Write(b)
	return out.String(), nil
}

// EnsureNetwork creates a bridge. An internal one has no internet and no address
// of the host on it.
func (c *Client) EnsureNetwork(ctx context.Context, name string, internal bool, labels map[string]string) error {
	const mode = "com.docker.network.bridge.gateway_mode_ipv4"
	var n struct {
		Internal   bool
		EnableIPv6 bool
		Labels     map[string]string
		Options    map[string]string
	}
	err := c.do(ctx, "GET", "/networks/"+url.PathEscape(name), nil, &n)
	if err == nil {
		// A link network that is not internal would be a leak.
		if n.Internal != internal || n.EnableIPv6 || internal && n.Options[mode] != "isolated" || n.Labels["tim.silo"] != labels["tim.silo"] {
			return fmt.Errorf("network %s exists with unsafe settings; remove it first", name)
		}
		return nil
	}
	if !NotFound(err) {
		return err
	}
	opts := map[string]string{}
	if internal {
		opts[mode] = "isolated"
	}
	return c.do(ctx, "POST", "/networks/create", map[string]any{"Name": name, "Driver": "bridge", "Internal": internal,
		"EnableIPv6": false, "Attachable": false, "Labels": labels, "Options": opts}, nil)
}

// Subnet returns a network's IPv4 subnet.
func (c *Client) Subnet(ctx context.Context, name string) (string, error) {
	var n struct {
		IPAM struct{ Config []struct{ Subnet string } }
	}
	if err := c.do(ctx, "GET", "/networks/"+url.PathEscape(name), nil, &n); err != nil {
		return "", err
	}
	for _, x := range n.IPAM.Config {
		if ip, _, err := net.ParseCIDR(x.Subnet); err == nil && ip.To4() != nil {
			return x.Subnet, nil
		}
	}
	return "", fmt.Errorf("network %s has no subnet", name)
}

// APIVersion is the newest API the daemon speaks, e.g. 1.48 for Docker 28.
func (c *Client) APIVersion(ctx context.Context) (major, minor int, err error) {
	var v struct{ ApiVersion string }
	if err = c.do(ctx, "GET", "/version", nil, &v); err != nil {
		return
	}
	_, err = fmt.Sscanf(v.ApiVersion, "%d.%d", &major, &minor)
	return
}
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.do(ctx, "DELETE", "/networks/"+url.PathEscape(name), nil, nil)
	if NotFound(err) {
		return nil
	}
	return err
}
func (c *Client) Connect(ctx context.Context, network, container string, aliases ...string) error {
	err := c.do(ctx, "POST", "/networks/"+url.PathEscape(network)+"/connect", map[string]any{"Container": container,
		"EndpointConfig": map[string]any{"Aliases": aliases}}, nil)
	var e *Error
	if errors.As(err, &e) && strings.Contains(e.Msg, "already exists") {
		return nil
	}
	return err
}
func (c *Client) Disconnect(ctx context.Context, network, container string) error {
	err := c.do(ctx, "POST", "/networks/"+url.PathEscape(network)+"/disconnect", map[string]any{"Container": container, "Force": true}, nil)
	var e *Error
	if NotFound(err) || errors.As(err, &e) && strings.Contains(e.Msg, "not connected") {
		return nil
	}
	return err
}
func (c *Client) HasImage(ctx context.Context, ref string) bool {
	return c.do(ctx, "GET", "/images/"+ref+"/json", nil, nil) == nil
}
func (c *Client) Pull(ctx context.Context, ref string) error {
	var b []byte
	if err := c.do(ctx, "POST", "/images/create?fromImage="+url.QueryEscape(ref), nil, &b); err != nil {
		return err
	}
	if i := bytes.Index(b, []byte(`"error"`)); i >= 0 {
		return fmt.Errorf("pulling %s failed", ref)
	}
	return nil
}
