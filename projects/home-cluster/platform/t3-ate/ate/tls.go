package ate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// fileCache re-reads a projected file when its modification time or size
// changes. kubelet rotates ClusterTrustBundle projections in place, so a
// long-lived client must follow updates without restarting.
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
		return nil, errors.New("no certificate in trust bundle")
	}
	return pool, nil
}

// tlsSource provides a client tls.Config that verifies server certificates
// against a live-reloaded CA trust bundle on every handshake.
type tlsSource struct {
	ca  *fileCache[*x509.CertPool]
	now func() time.Time
}

func newTLSSource(caFile string) *tlsSource {
	return &tlsSource{
		ca:  &fileCache[*x509.CertPool]{path: caFile, parse: parsePool},
		now: time.Now,
	}
}

// ClientTLS returns a client TLS configuration that checks serverName against
// the CA bundle in caFile. It reads the bundle again for each handshake, so a CA
// rotation needs no restart. The bundle must be readable now.
func ClientTLS(caFile, serverName string) (*tls.Config, error) {
	if serverName == "" {
		return nil, errors.New("tls server name is required")
	}
	src := newTLSSource(caFile)
	if _, err := src.ca.get(); err != nil {
		return nil, err
	}
	return src.tlsConfig(serverName), nil
}

// tlsConfig returns a client TLS configuration that verifies the peer
// certificate against the current trust bundle and serverName on every
// handshake. Go's default verifier pins RootCAs at dial time, so verification
// is performed in VerifyConnection with a fresh pool.
func (s *tlsSource) tlsConfig(serverName string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
		// Verification happens in VerifyConnection with a live-reloaded pool.
		InsecureSkipVerify: true, //nolint:gosec // verified in VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if serverName == "" {
				return errors.New("tls server name is required")
			}
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server sent no certificate")
			}
			pool, err := s.ca.get()
			if err != nil {
				return err
			}
			inter := x509.NewCertPool()
			for _, cert := range cs.PeerCertificates[1:] {
				inter.AddCert(cert)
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
}

// bearerFile implements credentials.PerRPCCredentials by reading a projected
// ServiceAccount token file on every RPC so kubelet token rotation takes
// effect immediately.
type bearerFile struct {
	path string
}

func (b bearerFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	data, err := os.ReadFile(b.path)
	if err != nil {
		return nil, fmt.Errorf("read token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, errors.New("token file is empty")
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (bearerFile) RequireTransportSecurity() bool { return true }
