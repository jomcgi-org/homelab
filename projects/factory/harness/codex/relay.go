// The host listener enforces explorer egress over a private Unix socket.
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

func hostHandler(endpoint *url.URL, readHost string, transport http.RoundTripper) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var target url.URL
		headers := http.Header{}
		host, path, read := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		switch {
		case r.URL.IsAbs() || r.Header.Get("Upgrade") != "":
		case r.Method == http.MethodPost && r.URL.RequestURI() == "/chat/completions":
			target = *endpoint
			headers.Set("Content-Type", "application/json")
			headers.Set("Authorization", "Bearer placeholder")
		case read && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			(host == "github.com" || host == "api.github.com" || host == "raw.githubusercontent.com"):
			target = url.URL{Scheme: "http", Host: readHost, Path: "/" + host + "/" + path, RawQuery: r.URL.RawQuery}
		}
		if target.Host == "" {
			log.Printf("refused explorer request method=%q host=%q", r.Method, host)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		proxy := httputil.ReverseProxy{Transport: transport, Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL = &target
			req.Out.Host = target.Host
			req.Out.Header = headers
			req.Out.Trailer = nil
			if r.Method != http.MethodPost {
				req.Out.Body = nil
				req.Out.ContentLength = 0
				req.Out.TransferEncoding = nil
			}
		}}
		proxy.ServeHTTP(w, r)
	})
}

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
		handler = hostHandler(endpoint, os.Getenv("FACTORY_EXPLORER_READ_HOST"), &http.Transport{})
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
