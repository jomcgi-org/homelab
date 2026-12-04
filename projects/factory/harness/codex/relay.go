// The host listener accepts one Pi API operation over a private Unix socket.
// Inside bubblewrap, the loopback listener forwards requests to that socket.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	mode, socket := os.Args[1], os.Args[2]
	var listener net.Listener
	var err error
	var handler http.Handler
	if mode == "host" {
		endpoint, err := url.Parse(os.Args[3])
		if err != nil || endpoint.Hostname() == "" {
			log.Fatal("invalid relay endpoint")
		}
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/chat/completions"
		proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL = endpoint
			r.Out.Host = endpoint.Host
			r.Out.Header = http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer placeholder"}}
		}, Transport: &http.Transport{}}
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.RequestURI() != "/chat/completions" || r.Header.Get("Upgrade") != "" {
				http.NotFound(w, r)
				return
			}
			proxy.ServeHTTP(w, r)
		})
		listener, err = net.Listen("unix", socket)
		if err != nil {
			log.Fatal(err)
		}
	} else {
		handler = &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "relay"
		}, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
		listener, err = net.Listen("tcp4", "127.0.0.1:18080")
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile("/tmp/relay-ready", nil, 0o600); err != nil {
			log.Fatal(err)
		}
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(server.Serve(listener))
}
