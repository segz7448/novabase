package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/segz7448/novabase/core"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

const recoveryHandlerKey = "@novaRecoveryHandler"
const recoveryServerKey = "@novaRecoveryServer"

var errRecoveryRestart = errors.New("owner requested normal startup")

func SetRecoveryHandler(app core.App, handler http.Handler) {
	app.Store().Set(recoveryHandlerKey, handler)
}
func RecoveryHandler(app core.App) http.Handler {
	h, _ := app.Store().Get(recoveryHandlerKey).(http.Handler)
	return h
}
func CloseRecoveryServer(app core.App) {
	if srv, ok := app.Store().Get(recoveryServerKey).(*http.Server); ok {
		_ = srv.Close()
	}
}

func serveRecovery(app core.App, handler http.Handler, httpAddr, httpsAddr, certFile, keyFile string, domains []string, out io.Writer) error {
	addr := httpAddr
	if httpsAddr != "" {
		addr = httpsAddr
	}
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	host, _, _ := net.SplitHostPort(addr)
	loopback := net.ParseIP(host).IsLoopback() || host == "localhost"
	// Do not infer a secure client connection from proxy headers. A public HTTP
	// listener has status only; proof can be supplied on TLS or in the local CLI.
	gate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.TLS == nil && !loopback {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Use HTTPS, a loopback listener, or the local recovery command to submit owner proof.", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: addr, Handler: gate, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10}
	app.Store().Set(recoveryServerKey, srv)
	defer app.Store().Remove(recoveryServerKey)
	var restarting atomic.Bool
	stopped := make(chan struct{})
	drained := make(chan struct{})
	defer close(stopped)
	if control, ok := handler.(interface{ RecoveryRestartSignal() <-chan struct{} }); ok {
		go func() {
			select {
			case <-stopped:
			case <-control.RecoveryRestartSignal():
				restarting.Store(true)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = srv.Shutdown(ctx)
				close(drained)
			}
		}()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	fmt.Fprintf(out, "NovaBase is in owner recovery mode on %s. Open /_/recovery or run the local recovery command.\n", listener.Addr())
	if httpsAddr == "" {
		err = srv.Serve(listener)
	} else {
		if certFile != "" || keyFile != "" {
			if certFile == "" || keyFile == "" || httpAddr != "" {
				return errors.New("static TLS requires both certificate and key and no HTTP listener")
			}
			srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			if len(domains) == 0 {
				domains = []string{host}
			}
			manager := &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: autocert.DirCache(filepath.Join(app.DataDir(), core.LocalAutocertCacheDirName)), HostPolicy: autocert.HostWhitelist(domains...)}
			srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: manager.GetCertificate, NextProtos: []string{acme.ALPNProto}}
			if httpAddr != "" {
				aux := &http.Server{Addr: httpAddr, Handler: manager.HTTPHandler(gate), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
				go func() { _ = aux.ListenAndServe() }()
				defer func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					_ = aux.Shutdown(ctx)
				}()
			}
		}
		err = srv.ServeTLS(listener, certFile, keyFile)
	}
	if errors.Is(err, http.ErrServerClosed) {
		if restarting.Load() {
			<-drained
			return errRecoveryRestart
		}
		return nil
	}
	return err
}
