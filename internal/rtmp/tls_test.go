package rtmp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestHandshakeOverPipe(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	var serverErr, clientErr error
	go func() { defer wg.Done(); serverErr = ServerHandshake(s) }()
	go func() { defer wg.Done(); clientErr = ClientHandshake(c) }()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake timed out")
	}
	if serverErr != nil {
		t.Fatalf("server handshake: %v", serverErr)
	}
	if clientErr != nil {
		t.Fatalf("client handshake: %v", clientErr)
	}
}

func TestServerHandshakeRejectsBadVersion(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()
	go func() {
		c.Write([]byte{0x06}) // not RTMP version 3
	}()
	if err := ServerHandshake(s); err == nil {
		t.Fatal("expected error for unsupported version")
	}
}

// generateCert creates a self-signed ECDSA certificate with the given CN and
// returns PEM encoded cert and key.
func generateCert(t *testing.T, cn string, notBefore time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    notBefore,
		NotAfter:     notBefore.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func writeCertPair(t *testing.T, certFile, keyFile string, certPEM, keyPEM []byte, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(certFile, certPEM, 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Chtimes(certFile, mtime, mtime); err != nil {
		t.Fatalf("chtimes cert: %v", err)
	}
	if err := os.Chtimes(keyFile, mtime, mtime); err != nil {
		t.Fatalf("chtimes key: %v", err)
	}
}

func dialCertCN(t *testing.T, ln net.Listener) string {
	t.Helper()
	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("tls dial: %v", err)
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		t.Fatal("no peer certificate")
	}
	return certs[0].Subject.CommonName
}

func TestCertReloaderOnReloadErrorCallback(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	c1, k1 := generateCert(t, "first.example.com", time.Now().Add(-time.Hour))
	writeCertPair(t, certFile, keyFile, c1, k1, base)

	reloader, err := NewCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatalf("NewCertReloader: %v", err)
	}
	var mu sync.Mutex
	var errs []error
	reloader.OnReloadError = func(err error) {
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		GetCertificate: reloader.GetCertificate,
		MinVersion:     tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.(*tls.Conn).Handshake()
			}(c)
		}
	}()
	if cn := dialCertCN(t, ln); cn != "first.example.com" {
		t.Fatalf("initial CN = %q", cn)
	}
	mu.Lock()
	if len(errs) != 0 {
		t.Fatalf("unexpected reload errors before failure: %v", errs)
	}
	mu.Unlock()

	// Break the certificate and bump its mtime: the handshake keeps serving the
	// previous certificate and the callback fires exactly once for this error.
	if err := os.WriteFile(certFile, []byte("not a certificate"), 0o644); err != nil {
		t.Fatalf("write broken cert: %v", err)
	}
	brokenAt := base.Add(time.Minute)
	_ = os.Chtimes(certFile, brokenAt, brokenAt)
	dialCertCN(t, ln)
	dialCertCN(t, ln)
	mu.Lock()
	if len(errs) != 1 {
		t.Fatalf("reload error callbacks = %d, want 1 (deduplicated per distinct error)", len(errs))
	}
	mu.Unlock()

	// Recover with a new valid pair; no further error callbacks fire.
	c2, k2 := generateCert(t, "second.example.com", time.Now().Add(-time.Minute))
	writeCertPair(t, certFile, keyFile, c2, k2, base.Add(2*time.Minute))
	if cn := dialCertCN(t, ln); cn != "second.example.com" {
		t.Fatalf("CN after recovery = %q, want second.example.com", cn)
	}
	mu.Lock()
	if len(errs) != 1 {
		t.Fatalf("reload error callbacks after recovery = %d, want 1", len(errs))
	}
	mu.Unlock()
}

func TestCertReloaderHotReload(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	c1, k1 := generateCert(t, "first.example.com", time.Now().Add(-time.Hour))
	writeCertPair(t, certFile, keyFile, c1, k1, base)

	reloader, err := NewCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatalf("NewCertReloader: %v", err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		GetCertificate: reloader.GetCertificate,
		MinVersion:     tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.(*tls.Conn).Handshake()
			}(c)
		}
	}()

	if cn := dialCertCN(t, ln); cn != "first.example.com" {
		t.Fatalf("initial CN = %q, want first.example.com", cn)
	}

	// Simulate Caddy renewing the certificate: replace both files with new
	// content and a newer modification time, without touching the listener.
	c2, k2 := generateCert(t, "second.example.com", time.Now().Add(-time.Minute))
	writeCertPair(t, certFile, keyFile, c2, k2, base.Add(time.Minute))
	if cn := dialCertCN(t, ln); cn != "second.example.com" {
		t.Fatalf("CN after renewal = %q, want second.example.com (hot reload failed)", cn)
	}

	// A broken renewal must NOT take the service down: keep serving the last good cert.
	if err := os.WriteFile(certFile, []byte("not a certificate"), 0o644); err != nil {
		t.Fatalf("write broken cert: %v", err)
	}
	brokenTime := base.Add(2 * time.Minute)
	_ = os.Chtimes(certFile, brokenTime, brokenTime)
	if cn := dialCertCN(t, ln); cn != "second.example.com" {
		t.Fatalf("CN after broken renewal = %q, want previous second.example.com", cn)
	}

	// Once valid files appear again, the reloader recovers.
	c3, k3 := generateCert(t, "third.example.com", time.Now().Add(-time.Minute))
	writeCertPair(t, certFile, keyFile, c3, k3, base.Add(3*time.Minute))
	if cn := dialCertCN(t, ln); cn != "third.example.com" {
		t.Fatalf("CN after recovery = %q, want third.example.com", cn)
	}
}

func TestCertReloaderMissingFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewCertReloader(filepath.Join(dir, "nope.crt"), filepath.Join(dir, "nope.key")); err == nil {
		t.Fatal("expected error for missing certificate files")
	}
	if _, err := NewCertReloader("", ""); err == nil {
		t.Fatal("expected error for empty paths")
	}
}

func TestCertReloaderConcurrent(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	c1, k1 := generateCert(t, "concurrent.example.com", time.Now().Add(-time.Hour))
	writeCertPair(t, certFile, keyFile, c1, k1, time.Now().Add(-time.Hour))
	r, err := NewCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatalf("NewCertReloader: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				cert, err := r.GetCertificate(nil)
				if err != nil || cert == nil {
					t.Errorf("GetCertificate: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
