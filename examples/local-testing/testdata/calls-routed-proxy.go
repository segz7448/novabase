// Loopback HTTPS reverse-proxy for the isolated Calls regression harness.
package main

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: calls-routed-proxy <listen-address> <certificate> <key>")
	}
	upstream, err := url.Parse("http://127.0.0.1:8090")
	if err != nil {
		log.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	server := &http.Server{Addr: os.Args[1], Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServeTLS(os.Args[2], os.Args[3]))
}
