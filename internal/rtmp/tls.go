package rtmp

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"
)

// CertReloader serves a TLS certificate loaded from disk and transparently
// reloads it when the certificate or key file changes on disk (for example
// when Caddy renews a certificate). Concurrent handshakes take a read lock on
// the fast path; only a detected change takes the write lock and reloads.
type CertReloader struct {
	// OnReloadError, when set before the reloader starts serving handshakes, is
	// called once per distinct error whenever a hot reload fails (the previous
	// certificate is kept). It runs while the reload lock is held and must not
	// block.
	OnReloadError func(err error)

	mu       sync.RWMutex
	certFile string
	keyFile  string
	cert     *tls.Certificate
	certMod  time.Time
	keyMod   time.Time
	certSize int64
	lastErr  string
}

// NewCertReloader loads the certificate pair and returns a reloader.
func NewCertReloader(certFile, keyFile string) (*CertReloader, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("rtmp tls: cert and key file paths are required")
	}
	r := &CertReloader{certFile: certFile, keyFile: keyFile}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

// reloadLocked loads the certificate pair from disk. The caller must hold r.mu for writing.
func (r *CertReloader) reloadLocked() error {
	certInfo, err := os.Stat(r.certFile)
	if err != nil {
		return fmt.Errorf("rtmp tls: stat cert file: %w", err)
	}
	keyInfo, err := os.Stat(r.keyFile)
	if err != nil {
		return fmt.Errorf("rtmp tls: stat key file: %w", err)
	}
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("rtmp tls: load key pair: %w", err)
	}
	r.cert = &cert
	r.certMod = certInfo.ModTime()
	r.keyMod = keyInfo.ModTime()
	r.certSize = certInfo.Size()
	r.lastErr = ""
	return nil
}

// GetCertificate implements tls.Config.GetCertificate. On every TLS handshake
// it compares the certificate and key files' modification times and sizes with
// the loaded copy and reloads them when they changed. If a reload fails, the
// previously loaded certificate is kept so existing service is not interrupted.
func (r *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	// Fast path: read-lock and compare file metadata against the loaded pair.
	r.mu.RLock()
	cert, certMod, keyMod, certSize := r.cert, r.certMod, r.keyMod, r.certSize
	r.mu.RUnlock()

	if cert != nil {
		certInfo, certErr := os.Stat(r.certFile)
		keyInfo, keyErr := os.Stat(r.keyFile)
		certChanged := certErr == nil && (!certInfo.ModTime().Equal(certMod) || certInfo.Size() != certSize)
		keyChanged := keyErr == nil && !keyInfo.ModTime().Equal(keyMod)
		if !certChanged && !keyChanged {
			return cert, nil
		}
	}

	// Slow path: re-check under the write lock and reload if still changed.
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.cert == nil {
		if err := r.reloadLocked(); err != nil {
			return nil, err
		}
		return r.cert, nil
	}
	certInfo, certErr := os.Stat(r.certFile)
	keyInfo, keyErr := os.Stat(r.keyFile)
	if certErr == nil && keyErr == nil {
		certChanged := !certInfo.ModTime().Equal(r.certMod) || certInfo.Size() != r.certSize
		keyChanged := !keyInfo.ModTime().Equal(r.keyMod)
		if certChanged || keyChanged {
			if err := r.reloadLocked(); err != nil {
				if r.lastErr != err.Error() {
					r.lastErr = err.Error()
					log.Printf("rtmp tls: certificate reload failed, keeping previous certificate: %v", err)
					if r.OnReloadError != nil {
						r.OnReloadError(err)
					}
				}
			}
		}
	}
	return r.cert, nil
}
