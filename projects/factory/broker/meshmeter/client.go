// invariant: FACT-12
package meshmeter

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	"github.com/jomcgi/homelab/projects/factory/broker/config"
)

func dial(cfg config.MeshMeter) (*grpc.ClientConn, error) {
	if _, err := loadCA(cfg.CAFile); err != nil {
		return nil, err
	}
	return grpc.NewClient(cfg.Endpoint,
		grpc.WithTransportCredentials(caFile{credentials.NewTLS(nil), cfg.CAFile}),
		grpc.WithPerRPCCredentials(tokenFile(cfg.TokenFile)),
		grpc.WithNoProxy(),
		grpc.WithDisableServiceConfig(),
		// The default waits up to two minutes before it connects again.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 2 * time.Second},
			MinConnectTimeout: callLimit,
		}),
		// A gRPC server refuses pings more often than each five minutes. The
		// timeout also closes a connection that no longer carries packets.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 6 * time.Minute, Timeout: callLimit}),
	)
}

func loadCA(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the meter CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("the meter CA file has no certificate")
	}
	return pool, nil
}

// caFile verifies the meter with the CA file as it is at each handshake, so a
// new CA needs no restart.
type caFile struct {
	credentials.TransportCredentials
	path string
}

func (c caFile) ClientHandshake(ctx context.Context, authority string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	pool, err := loadCA(c.path)
	if err != nil {
		return nil, nil, err
	}
	return credentials.NewTLS(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}).ClientHandshake(ctx, authority, conn)
}

func (c caFile) Clone() credentials.TransportCredentials {
	return caFile{c.TransportCredentials.Clone(), c.path}
}

// tokenFile sends the projected token as it is at each call. The kubelet
// replaces the file before the token expires.
type tokenFile string

func (f tokenFile) read() (string, error) {
	raw, err := os.ReadFile(string(f))
	if err != nil {
		return "", fmt.Errorf("read the projected token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("the projected token is empty")
	}
	return token, nil
}

func (f tokenFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token, err := f.read()
	if err != nil {
		return nil, err
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (tokenFile) RequireTransportSecurity() bool { return true }

func mintClient() *http.Client {
	return &http.Client{
		// No proxy: the request carries a service credential.
		Transport:     &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type subject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type unitLimit struct {
	UnitKind string `json:"unit_kind"`
	MaxUnits uint64 `json:"max_units"`
}

type mintRequest struct {
	Subjects     []subject   `json:"subjects"`
	Limits       []unitLimit `json:"limits"`
	ActorUID     string      `json:"actor_uid"`
	ActivationID string      `json:"activation_id"`
	SessionID    string      `json:"session_id"`
	RequestID    string      `json:"request_id"`
	TraceID      string      `json:"trace_id"`
	TTLSeconds   int         `json:"ttl_seconds"`
}

// mintToken gets the charge token of c from the session mesh. A token that is
// not used reserves nothing, so a failure leaves nothing to undo.
func (m *Meter) mintToken(ctx context.Context, c *call) error {
	credential, err := tokenFile(m.mintTokenFile).read()
	if err != nil {
		return err
	}
	in := mintRequest{
		Limits:   []unitLimit{{unitKind, c.units}},
		ActorUID: c.actor.ActorUID, ActivationID: c.actor.ActorUID, SessionID: c.actor.ActorName,
		RequestID: c.id, TraceID: c.traceID, TTLSeconds: int(leaseTime.Seconds()),
	}
	for _, s := range m.subjects(c) {
		in.Subjects = append(in.Subjects, subject{s.Kind, s.Id})
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.mintURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+credential)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.mint.Do(req)
	if err != nil {
		return fmt.Errorf("mint a charge token: %w", err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("mint a charge token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The session mesh answers with a fixed reason, never with input.
		return fmt.Errorf("mint a charge token: status %d: %.200q", resp.StatusCode, answer)
	}
	var out struct {
		ChargeToken string `json:"charge_token"`
	}
	if err := json.Unmarshal(answer, &out); err != nil || out.ChargeToken == "" {
		return errors.New("mint a charge token: the answer has no token")
	}
	c.token = out.ChargeToken
	return nil
}
