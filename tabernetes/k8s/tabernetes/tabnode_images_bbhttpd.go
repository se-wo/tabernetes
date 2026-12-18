package main

// httpd of busybox. The image busybox has the applet httpd, a small static
// file server that is not Apache: `httpd -f -p 8080 -h /www` serves the files
// under /www on port 8080. The name httpd is taken by the image httpd
// (httpdProg), so httpdProg hands the busybox image to busyboxHttpd. Found by
// the parity table (docs/docker-node-check/parity.sh): the same pod served
// on a Docker node but not on the tab.

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"mvdan.cc/sh/v3/interp"
)

// bbHttpdOpts are the flags of busybox httpd that matter here. -i (inetd),
// -u (user), -r (realm), -c (config), -m and -e/-d (helpers) are accepted and
// ignored.
type bbHttpdOpts struct {
	foreground bool
	verbose    bool
	addr       string // [IP:]PORT
	home       string
}

func parseBusyboxHttpd(args []string) (bbHttpdOpts, error) {
	o := bbHttpdOpts{addr: "80", home: "."}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			return o, fmt.Errorf("unexpected argument %q", a)
		}
		// Grouped flags like -fv, and values glued to the flag like -p8080.
		for j := 1; j < len(a); j++ {
			switch c := a[j]; c {
			case 'f':
				o.foreground = true
			case 'v':
				o.verbose = true
			case 'i':
			case 'p', 'h', 'u', 'r', 'c', 'm', 'e', 'd':
				val := a[j+1:]
				if val == "" {
					if i+1 >= len(args) {
						return o, fmt.Errorf("option requires an argument -- '%c'", c)
					}
					i++
					val = args[i]
				}
				switch c {
				case 'p':
					o.addr = val
				case 'h':
					o.home = val
				}
				j = len(a)
			default:
				return o, fmt.Errorf("invalid option -- '%c'", c)
			}
		}
	}
	return o, nil
}

// listenAddr turns the -p value of busybox httpd into host:port.
func (o bbHttpdOpts) listenAddr() string {
	if _, err := strconv.Atoi(o.addr); err == nil {
		return ":" + o.addr
	}
	if _, _, err := net.SplitHostPort(o.addr); err == nil {
		return o.addr
	}
	return ":" + o.addr
}

const bbHttpdUsage = "Usage: httpd [-ifv[v]] [-c CONFFILE] [-p [IP:]PORT] [-u USER[:GRP]] [-r REALM] [-h HOME]\nor httpd -d/-e/-m STRING\n"

// busyboxHttpd runs httpd of busybox: in the foreground with -f, else in the
// background of the container, as the real one forks.
func busyboxHttpd(ctx context.Context, hc interp.HandlerContext, args []string) error {
	o, err := parseBusyboxHttpd(args)
	if err != nil {
		fmt.Fprintf(hc.Stderr, "httpd: %v\n%s", err, bbHttpdUsage)
		return interp.ExitStatus(1)
	}
	home := o.home
	if !path.IsAbs(home) {
		home = path.Join(hc.Dir, home)
	}
	ln, err := listenPod(ctx, o.listenAddr())
	if err != nil {
		fmt.Fprintf(hc.Stderr, "httpd: bind: %v\n", unwrap(err))
		return interp.ExitStatus(1)
	}
	var log io.Writer
	if o.verbose {
		log = &syncWriter{w: hc.Stderr}
	}
	h := busyboxHttpdHandler(containerFS(ctx), home, log)
	if o.foreground {
		return serveListeners(ctx, hc, "httpd", h, ln)
	}
	go serveListeners(ctx, hc, "httpd", h, ln)
	return nil
}

// busyboxHttpdHandler serves the files under home like busybox httpd: GET
// and HEAD, index.html for a directory, a redirect for a directory without
// the slash, and the short HTML error pages of busybox. With log, it writes
// one line per request as -v does.
func busyboxHttpdHandler(real func(string) string, home string, log io.Writer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := bbHttpdServe(w, r, real, home)
		if log != nil {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			fmt.Fprintf(log, "[::ffff:%s]:%s: response:%d\n", host, portOf(r.RemoteAddr), code)
		}
	})
}

func portOf(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}

func bbHttpdError(w http.ResponseWriter, r *http.Request, code int, text string) int {
	title := strconv.Itoa(code) + " " + http.StatusText(code)
	body := fmt.Sprintf("<HTML><HEAD><TITLE>%s</TITLE></HEAD>\n<BODY><H1>%s</H1>\n%s\n</BODY></HTML>\n", title, title, text)
	w.Header().Set("Content-type", "text/html")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		io.WriteString(w, body)
	}
	return code
}

func bbHttpdServe(w http.ResponseWriter, r *http.Request, real func(string) string, home string) int {
	w.Header().Set("Connection", "close")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return bbHttpdError(w, r, http.StatusNotImplemented, "The requested method is not recognized")
	}
	uri := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") && uri != "/" {
		uri += "/"
	}
	file := strings.TrimSuffix(home, "/") + uri
	fi, err := os.Stat(real(file))
	if err == nil && fi.IsDir() {
		if !strings.HasSuffix(uri, "/") {
			w.Header().Set("Location", uri+"/")
			return bbHttpdError(w, r, http.StatusFound, "")
		}
		file += "index.html"
		fi, err = os.Stat(real(file))
	}
	if err != nil || !fi.Mode().IsRegular() {
		return bbHttpdError(w, r, http.StatusNotFound, "The requested URL was not found")
	}
	f, err := os.Open(real(file))
	if err != nil {
		return bbHttpdError(w, r, http.StatusForbidden, "")
	}
	defer f.Close()
	ct, _, _ := strings.Cut(mime.TypeByExtension(path.Ext(file)), ";")
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-type", ct)
	w.Header().Set("Last-Modified", fi.ModTime().UTC().Format(http.TimeFormat))
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x"`, fi.ModTime().Unix(), fi.Size()))
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeContent(w, r, "", time.Time{}, f)
	return http.StatusOK
}
