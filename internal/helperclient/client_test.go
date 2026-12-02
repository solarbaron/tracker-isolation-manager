package helperclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"tim/internal/helper"
	"tim/internal/spec"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "h.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: h}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return New(sock)
}

func TestCallSendsTheRequest(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in helper.Request
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			t.Error(err)
		}
		if r.Method != "POST" || r.URL.Path != "/status" || in.Silo.Slug != "alpha" || in.Part != "qbit" {
			t.Errorf("got %s %s %+v", r.Method, r.URL.Path, in)
		}
		json.NewEncoder(w).Encode(helper.Response{Parts: map[string]helper.PartState{"qbit": {State: "running", Broken: true}}})
	})
	r, err := c.Call(context.Background(), "status", helper.Request{Silo: spec.Silo{Slug: "alpha"}, Part: "qbit"})
	if err != nil || !r.Parts["qbit"].Broken {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestErrorsBecomeErrors(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"error field": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"error":"the VPN is not running"}`) },
		"http status": func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", 404) },
		"empty":       func(http.ResponseWriter, *http.Request) {},
		"not json":    func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "oops") },
		"cut off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, `{}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := serve(t, h).Call(context.Background(), "torrent-stop", helper.Request{}); err == nil {
				t.Fatal("an error was swallowed")
			}
		})
	}
}

func TestNoSocketAndBadAction(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "missing.sock"))
	begin := time.Now()
	if _, err := c.Call(context.Background(), "status", helper.Request{}); !errors.Is(err, ErrUnreachable) || time.Since(begin) > time.Second {
		t.Fatal(err, time.Since(begin))
	}
	if _, err := c.Call(context.Background(), "../status", helper.Request{}); err == nil {
		t.Fatal("bad action accepted")
	}
}

// A socket nobody accepts on, with a full queue, looks like a hung helper. The
// action timeout of minutes must not apply to connecting.
func TestFullSocketFailsFast(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "h.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if c, err := net.DialTimeout("unix", sock, 100*time.Millisecond); err == nil {
			defer c.Close()
		}
	}
	begin := time.Now()
	_, err = New(sock).Call(context.Background(), "torrent-stop", helper.Request{})
	if !errors.Is(err, ErrUnreachable) || time.Since(begin) > dialWait+2*time.Second {
		t.Fatal(err, time.Since(begin))
	}
}

func TestLargeDownloads(t *testing.T) {
	want := bytes.Repeat([]byte{7}, 20<<20)
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(helper.Response{Downloads: []helper.Download{{Name: "a.torrent", Data: want}}})
	})
	r, err := c.Call(context.Background(), "take-downloads", helper.Request{Slug: "alpha"})
	if err != nil || len(r.Downloads) != 1 || !bytes.Equal(r.Downloads[0].Data, want) {
		t.Fatal(err)
	}
}

func TestContextEndsACall(t *testing.T) {
	stop := make(chan struct{})
	c := serve(t, func(http.ResponseWriter, *http.Request) { <-stop })
	defer close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if _, err := c.Call(ctx, "network", helper.Request{}); err == nil || time.Since(begin) > 3*time.Second {
		t.Fatal(err, time.Since(begin))
	}
}

func TestSurvivesAHelperRestart(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "h.sock")
	c := New(sock)
	for range 2 {
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") })}
		go s.Serve(l)
		if _, err := c.Call(context.Background(), "status", helper.Request{}); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}
