package main

import (
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/sunshineplan/limiter"
	"golang.org/x/time/rate"
)

var (
	notAllow     = newSometimes(time.Minute)
	authRequired = newSometimes(time.Minute)
	authFailed   = newSometimes(time.Minute)
)

func newSometimes(interval time.Duration) *rate.Sometimes { return &rate.Sometimes{Interval: interval} }

func watchFile(file string, fnChange, fnRemove func()) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	if err = w.Add(filepath.Dir(file)); err != nil {
		return err
	}

	go func() {
		for {
			select {
			case err, ok := <-w.Errors:
				if !ok {
					accessLogger.Println(file, "watcher closed")
					return
				}
				errorLogger.Print(err)
			case event, ok := <-w.Events:
				if !ok {
					accessLogger.Println(file, "watcher closed")
					return
				}
				if event.Name == file {
					accessLogger.Println(file, "operation:", event.Op)
					switch {
					case event.Has(fsnotify.Create), event.Has(fsnotify.Write):
						fnChange()
					case event.Has(fsnotify.Remove), event.Has(fsnotify.Rename):
						fnRemove()
					}
				}
			}
		}
	}()

	return nil
}

func transfer(dst, src net.Conn, user user, lim *limiter.Limiter) {
	defer dst.Close()
	defer src.Close()
	if lim == nil {
		io.Copy(count(user, dst), src)
	} else {
		io.Copy(count(user, lim.Writer(dst)), src)
	}
}

func parseProxy(s string) *url.URL {
	accessLogger.Debug("Parse proxy: " + s)
	u, err := url.Parse(s)
	if err != nil {
		errorLogger.Fatalln("bad proxy address:", s)
	}
	accessLogger.Debug("Proxy ready")
	return u
}

// Hop-by-hop headers. These are removed when sent to the backend.
// As of RFC 7230, hop-by-hop headers are required to appear in the
// Connection header field. These are the headers defined by the
// obsoleted RFC 2616 (section 13.5.1) and are used for backward
// compatibility.
var hopHeaders = []string{
	"Connection",
	"Proxy-Connection", // non-standard but still sent by libcurl and rejected by e.g. google
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",      // canonicalized version of "TE"
	"Trailer", // not Trailers per URL above; https://www.rfc-editor.org/errata_search.php?eid=4522
	"Transfer-Encoding",
	"Upgrade",
	"HTTP2-Settings", // RFC 7540
}

// removeHopByHopHeaders removes hop-by-hop headers.
// https://github.com/golang/go/blob/master/src/net/http/httputil/reverseproxy.go#L714
func removeHopByHopHeaders(h http.Header) {
	// RFC 7230, section 6.1: Remove headers listed in the "Connection" header.
	for _, f := range h["Connection"] {
		for sf := range strings.SplitSeq(f, ",") {
			if sf = textproto.TrimString(sf); sf != "" {
				h.Del(sf)
			}
		}
	}
	// RFC 2616, section 13.5.1: Remove a set of known hop-by-hop headers.
	// This behavior is superseded by the RFC 7230 Connection header, but
	// preserve it for backwards compatibility.
	for _, f := range hopHeaders {
		h.Del(f)
	}
}
