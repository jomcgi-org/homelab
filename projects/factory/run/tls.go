package run

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// fileCache re-reads a projected file when its modification time or size
// changes. kubelet rotates the pod certificate and trust bundle in place, so a
// long-lived process follows them without restarting.
type fileCache[T any] struct {
	path  string
	parse func([]byte) (T, error)

	mu    sync.Mutex
	mtime time.Time
	size  int64
	value T
	ok    bool
}

func (c *fileCache[T]) get() (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Stat(c.path)
	if err != nil {
		var zero T
		return zero, err
	}
	if c.ok && info.ModTime().Equal(c.mtime) && info.Size() == c.size {
		return c.value, nil
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		var zero T
		return zero, err
	}
	v, err := c.parse(data)
	if err != nil {
		var zero T
		return zero, fmt.Errorf("%s: %w", c.path, err)
	}
	c.value, c.mtime, c.size, c.ok = v, info.ModTime(), info.Size(), true
	return v, nil
}

func parsePool(data []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("no certificate in the trust bundle")
	}
	return pool, nil
}

func parseKeyPair(data []byte) (*tls.Certificate, error) {
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	return &cert, nil
}

// TLSSource builds TLS client configurations backed by rotating projected files.
type TLSSource struct {
	ca   *fileCache[*x509.CertPool]
	cert *fileCache[*tls.Certificate]
	now  func() time.Time
}

// NewTLSSource creates a TLSSource reading CA roots from caFile and the P-384
// pod client certificate bundle from certFile.
func NewTLSSource(caFile, certFile string) *TLSSource {
	return &TLSSource{
		ca:   &fileCache[*x509.CertPool]{path: caFile, parse: parsePool},
		cert: &fileCache[*tls.Certificate]{path: certFile, parse: parseKeyPair},
		now:  time.Now,
	}
}

// Config returns a client TLS config that verifies the server certificate
// against the current trust bundle and serverName on every handshake. When
// withClientCert is true, it presents the rotating pod certificate.
func (s *TLSSource) Config(serverName string, withClientCert bool) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
		// Verification happens in VerifyConnection with a freshly loaded pool.
		InsecureSkipVerify: true, //nolint:gosec // verified in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server sent no certificate")
			}
			pool, err := s.ca.get()
			if err != nil {
				return err
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			_, err = cs.PeerCertificates[0].Verify(x509.VerifyOptions{
				DNSName:       serverName,
				Roots:         pool,
				Intermediates: inter,
				CurrentTime:   s.now(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			return err
		},
	}
	if withClientCert {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return s.cert.get()
		}
	}
	return cfg
}
