package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBusyboxHttpdFlags(t *testing.T) {
	for _, c := range []struct {
		args       []string
		fg, v      bool
		addr, home string
		err        bool
	}{
		{args: nil, addr: ":80", home: "."},
		{args: []string{"-f", "-p", "8080", "-h", "/www"}, fg: true, addr: ":8080", home: "/www"},
		{args: []string{"-fvp8080", "-h/www"}, fg: true, v: true, addr: ":8080", home: "/www"},
		{args: []string{"-p", "127.0.0.1:81"}, addr: "127.0.0.1:81", home: "."},
		{args: []string{"-f", "-c", "/etc/httpd.conf", "-u", "www", "-p", "80"}, fg: true, addr: ":80", home: "."},
		{args: []string{"-x"}, err: true},
		{args: []string{"-p"}, err: true},
		{args: []string{"/www"}, err: true},
	} {
		o, err := parseBusyboxHttpd(c.args)
		if c.err {
			if err == nil {
				t.Errorf("%q: no error", c.args)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
			continue
		}
		if o.foreground != c.fg || o.verbose != c.v || o.listenAddr() != c.addr || o.home != c.home {
			t.Errorf("%q: got %+v (addr %s)", c.args, o, o.listenAddr())
		}
	}
}

func TestBusyboxHttpdServe(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "www", "sub"), 0o755)
	os.MkdirAll(filepath.Join(root, "www", "empty"), 0o755)
	os.WriteFile(filepath.Join(root, "www", "index.html"), []byte("web-1\n"), 0o644)
	os.WriteFile(filepath.Join(root, "www", "sub", "index.html"), []byte("sub\n"), 0o644)
	os.WriteFile(filepath.Join(root, "www", "a.txt"), []byte("a\n"), 0o644)
	real := func(p string) string { return filepath.Join(root, p) }
	var log bytes.Buffer
	srv := httptest.NewServer(busyboxHttpdHandler(real, "/www", &log))
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	get := func(method, p string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+p, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	if resp, body := get("GET", "/"); resp.StatusCode != 200 || body != "web-1\n" || resp.Header.Get("Content-Type") != "text/html" {
		t.Errorf("GET /: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Type"))
	}
	if resp, body := get("GET", "/a.txt"); resp.StatusCode != 200 || body != "a\n" {
		t.Errorf("GET /a.txt: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("GET", "/sub"); resp.StatusCode != 302 || resp.Header.Get("Location") != "/sub/" {
		t.Errorf("GET /sub: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := get("GET", "/sub/"); resp.StatusCode != 200 || body != "sub\n" {
		t.Errorf("GET /sub/: %d %q", resp.StatusCode, body)
	}
	if resp, body := get("GET", "/nope"); resp.StatusCode != 404 || !strings.Contains(body, "<H1>404 Not Found</H1>") {
		t.Errorf("GET /nope: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("GET", "/empty/"); resp.StatusCode != 404 {
		t.Errorf("GET /empty/: %d", resp.StatusCode)
	}
	if resp, _ := get("GET", "/../../etc/passwd"); resp.StatusCode != 404 {
		t.Errorf("GET outside home: %d", resp.StatusCode)
	}
	if resp, body := get("HEAD", "/"); resp.StatusCode != 200 || body != "" {
		t.Errorf("HEAD /: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("POST", "/"); resp.StatusCode != 501 {
		t.Errorf("POST /: %d", resp.StatusCode)
	}
	if !strings.Contains(log.String(), "response:200") || !strings.Contains(log.String(), "response:404") {
		t.Errorf("log: %q", log.String())
	}
}
