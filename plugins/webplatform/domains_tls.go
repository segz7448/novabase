package webplatform

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/segz7448/novabase/core"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

var errUnknownTLS = errors.New("hostname does not have an active verified TLS binding")

type domainCert struct {
	generation string
	cert       *tls.Certificate
	fetched    time.Time
	issue      string
}

type domainTLSCache struct {
	mu       sync.Mutex
	items    map[string]domainCert
	sessions map[string]domainSession
}

type domainSession struct {
	token  string
	config *tls.Config
}

func (c *domainTLSCache) session(p domain, base *tls.Config) (*tls.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.sessions[p.Host]; ok && v.token == p.Token {
		return v.config, nil
	}
	var ticket [32]byte
	if _, err := rand.Read(ticket[:]); err != nil {
		return nil, err
	}
	clone := base.Clone()
	clone.GetConfigForClient = nil
	// A reattached hostname gets a fresh ticket key even if its certificate
	// still covers the same name. The public TXT challenge is never a key.
	clone.SetSessionTicketKeys([][32]byte{ticket})
	if c.sessions == nil {
		c.sessions = map[string]domainSession{}
	}
	c.sessions[p.Host] = domainSession{token: p.Token, config: clone}
	return clone, nil
}

func (c *domainTLSCache) get(p domain) (domainCert, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.items[p.Host]
	return entry, ok && entry.generation == p.Token
}
func (c *domainTLSCache) save(p domain, cert *tls.Certificate, issue string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]domainCert{}
	}
	c.items[p.Host] = domainCert{generation: p.Token, cert: cert, fetched: time.Now(), issue: issue}
}
func (c *domainTLSCache) remove(host string) { c.mu.Lock(); defer c.mu.Unlock(); delete(c.items, host) }
func usableCert(cert *tls.Certificate, now time.Time) bool {
	return cert != nil && cert.Leaf != nil && !now.Before(cert.Leaf.NotBefore) && now.Before(cert.Leaf.NotAfter)
}
func (c *domainTLSCache) ready(p domain) bool {
	item, ok := c.get(p)
	return ok && usableCert(item.cert, time.Now())
}

func safeReadTLS(dir, filename string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("certificate input must be a regular PEM file under 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("certificate input exceeded size limit")
	}
	return data, nil
}

func imported(dir, host string) (*tls.Certificate, error) {
	cert, err := safeReadTLS(dir, host+".crt.pem")
	if err != nil {
		return nil, errors.New("Could not open the configured certificate file for this hostname")
	}
	key, err := safeReadTLS(dir, host+".key.pem")
	if err != nil {
		return nil, errors.New("Could not open the configured private key file for this hostname")
	}
	defer func() { clear(key) }()
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, errors.New("Certificate and private key are not a valid matching PEM pair")
	}
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, errors.New("Certificate could not be parsed")
		}
	}
	if err = pair.Leaf.VerifyHostname(host); err != nil {
		return nil, errors.New("The imported certificate does not cover this hostname")
	}
	if !usableCert(&pair, time.Now()) {
		return nil, errors.New("The imported certificate is expired or not valid yet")
	}
	return &pair, nil
}

func (d *domainService) tryImported(p domain, force bool) error {
	_, err, _ := d.checks.Do("imported\x00"+p.Host+"\x00"+p.Token, func() (any, error) { return nil, d.readImported(p, force) })
	return err
}

func (d *domainService) readImported(p domain, force bool) error {
	if d.cfg.certDir == "" {
		return errUnknownTLS
	}
	if cached, ok := d.tlsCache.get(p); !force && ok && time.Since(cached.fetched) < time.Minute {
		if usableCert(cached.cert, time.Now()) {
			return nil
		}
		if cached.issue != "" {
			return errors.New(cached.issue)
		}
	}
	select {
	case d.importSlots <- struct{}{}:
		defer func() { <-d.importSlots }()
	default:
		return errors.New("Certificate reader busy, retry shortly")
	}
	pair, err := imported(d.cfg.certDir, p.Host)
	if err != nil {
		d.tlsCache.save(p, nil, err.Error())
		return err
	}
	d.tlsCache.save(p, pair, "")
	return nil
}

func (d *domainService) installTLS(e *core.ServeEvent) {
	if e.CertManager != nil {
		d.reserved = e.CertManager.HostPolicy
	}
	if e.Server == nil || e.Server.TLSConfig == nil {
		return
	}
	orig := e.Server.TLSConfig.GetCertificate
	origConfig := e.Server.TLSConfig.GetConfigForClient
	// This hook also runs for resumed TLS sessions, where GetCertificate can
	// be skipped because the connection does not send a fresh certificate.
	e.Server.TLSConfig.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if name, err := domainHost(hello.ServerName); err == nil {
			if p, known := d.find(name); known {
				if !d.live(p) || (p.TLSMode != "acme" && p.TLSMode != "imported") {
					return nil, errUnknownTLS
				}
				return d.tlsCache.session(p, e.Server.TLSConfig)
			}
		}
		if origConfig != nil {
			return origConfig(hello)
		}
		return nil, nil
	}

	var mgr *autocert.Manager
	if d.cfg.acmeDirectory != "" {
		mgr = &autocert.Manager{
			Prompt: autocert.AcceptTOS,
			Client: &acme.Client{DirectoryURL: d.cfg.acmeDirectory, HTTPClient: d.cfg.acmeClient},
			Cache:  autocert.DirCache(filepath.Join(e.App.DataDir(), core.LocalAutocertCacheDirName, "novabase-sites")),
			HostPolicy: func(_ context.Context, sni string) error {
				name, err := domainHost(sni)
				if err != nil {
					return errUnknownTLS
				}
				p, ok := d.find(name)
				if !ok || !d.live(p) || p.TLSMode != "acme" {
					return errUnknownTLS
				}
				return nil
			},
		}
	}
	e.Server.TLSConfig.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		host, err := domainHost(hello.ServerName)
		var p domain
		var known bool
		if err == nil {
			p, known = d.find(host)
		}
		if !known {
			if orig != nil {
				return orig(hello)
			}
			return nil, nil
		}
		// Check even if autocert already has a cached certificate. Removing or
		// losing verification must disable both routing and issuance immediately.
		if !d.live(p) {
			return nil, errUnknownTLS
		}
		switch p.TLSMode {
		case "acme":
			if mgr == nil {
				return nil, errUnknownTLS
			}
			cert, err := mgr.GetCertificate(hello)
			if err != nil {
				d.tlsCache.save(p, nil, "The configured ACME CA has not issued a certificate; verify public port 443, hostname and CA settings")
				return nil, err
			}
			if !slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
				copy := *cert
				if copy.Leaf == nil && len(copy.Certificate) > 0 {
					copy.Leaf, _ = x509.ParseCertificate(copy.Certificate[0])
				}
				d.tlsCache.save(p, &copy, "")
			}
			return cert, nil
		case "imported":
			if err := d.tryImported(p, false); err != nil {
				return nil, err
			}
			found, _ := d.tlsCache.get(p)
			return found.cert, nil
		default:
			return nil, errUnknownTLS
		}
	}
}
