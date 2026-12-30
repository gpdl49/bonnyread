// Package lan serves the main listener for the desktop topology and its
// "Allow access from other devices" switch (13-deployment.md DEP-003): the
// TLS modes of DEP-013, a listener that is rebound between loopback and all
// interfaces at runtime, the DNS-rebinding guard, the `_bonnyread._tcp`
// advertisement (11-api-and-clients.md API-089) and the Windows firewall
// rule that the desktop app adds through its elevated helper.
package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// TLS modes (DEP-013).
const (
	TLSOff        = "off"
	TLSSelfSigned = "self-signed"
	TLSFiles      = "files"
)

const (
	selfSignedCert = "self-signed.crt"
	selfSignedKey  = "self-signed.key"
	// Clients pin the key, not the certificate, so a long validity keeps
	// the fingerprint stable. Browsers show a warning either way.
	selfSignedValidity = 20 * 365 * 24 * time.Hour
)

// Fingerprint is the lowercase hex SHA-256 of a certificate's DER
// SubjectPublicKeyInfo, the pin of API-082.
func Fingerprint(leaf *x509.Certificate) string {
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// LoadOrCreateSelfSigned returns the certificate in dir (normally
// `<data>/tls`), creating an ECDSA P-256 key and a self-signed certificate on
// first use (DEP-013). Files are mode 0600 in a 0700 directory.
func LoadOrCreateSelfSigned(dir string, hosts []string) (tls.Certificate, error) {
	certPath, keyPath := filepath.Join(dir, selfSignedCert), filepath.Join(dir, selfSignedKey)
	if cert, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		return withLeaf(cert)
	} else if !errors.Is(err, os.ErrNotExist) {
		return tls.Certificate{}, fmt.Errorf("read self-signed certificate: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Bonnyread"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(selfSignedValidity),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, host := range append([]string{"localhost", "127.0.0.1", "::1"}, hosts...) {
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else if host != "" {
			template.DNSNames = append(template.DNSNames, host)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	// The key is written first: a certificate without its key is never left
	// behind as the file that decides whether to create a new pair.
	if err := writeFileAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})); err != nil {
		return tls.Certificate{}, err
	}
	if err := writeFileAtomic(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return tls.Certificate{}, err
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	return withLeaf(cert)
}

func withLeaf(cert tls.Certificate) (tls.Certificate, error) {
	if cert.Leaf != nil {
		return cert, nil
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	cert.Leaf = leaf
	return cert, nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// fileCertificate serves BONNYREAD_TLS_CERT_FILE and BONNYREAD_TLS_KEY_FILE and reloads them when
// either file changes (DEP-013 `files`). A failed reload keeps the previous
// pair.
type fileCertificate struct {
	certPath, keyPath string
	every             time.Duration

	mu      sync.Mutex
	cert    *tls.Certificate
	stamp   string
	checked time.Time
}

func newFileCertificate(certPath, keyPath string) (*fileCertificate, error) {
	f := &fileCertificate{certPath: certPath, keyPath: keyPath, every: 10 * time.Second}
	if err := f.reload(time.Now()); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *fileCertificate) stampNow() (string, error) {
	c, err := os.Stat(f.certPath)
	if err != nil {
		return "", err
	}
	k, err := os.Stat(f.keyPath)
	if err != nil {
		return "", err
	}
	return fmt.Sprint(c.ModTime().UnixNano(), c.Size(), k.ModTime().UnixNano(), k.Size()), nil
}

func (f *fileCertificate) reload(now time.Time) error {
	f.checked = now
	stamp, err := f.stampNow()
	if err != nil {
		return err
	}
	if stamp == f.stamp && f.cert != nil {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(f.certPath, f.keyPath)
	if err != nil {
		return err
	}
	f.cert, f.stamp = &cert, stamp
	return nil
}

func (f *fileCertificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if now := time.Now(); now.Sub(f.checked) >= f.every {
		_ = f.reload(now)
	}
	return f.cert, nil
}
