package v2grants

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"time"

	"github.com/lib/pq"
)

const (
	// callLimit bounds each statement, so that a model call without an answer
	// from Postgres ends with a 503 instead of waiting.
	callLimit = 5 * time.Second
	// readLimit bounds each wait for bytes from Postgres. When a statement's
	// context ends, lib/pq asks the server to cancel the statement and then
	// still waits for its answer. A connection that no longer carries packets
	// never delivers that answer. The limit is longer than callLimit, so that
	// a server that does answer confirms the cancel first.
	readLimit = callLimit + 2*time.Second
)

// Open opens the factory_v2 database so that no statement waits for an answer
// for longer than readLimit.
func Open(dsn string) (*sql.DB, error) { return open(dsn, readLimit) }

func open(dsn string, readLimit time.Duration) (*sql.DB, error) {
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		// The driver's error can quote the connection string.
		return nil, errors.New("v2 grants database: connection string is not valid")
	}
	connector.Dialer(deadlineDialer{readLimit})
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(2)
	return db, nil
}

// deadlineDialer gives each read of its connections readLimit.
type deadlineDialer struct{ readLimit time.Duration }

func (d deadlineDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d deadlineDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return deadlineConn{conn, d.readLimit}, nil
}

type deadlineConn struct {
	net.Conn
	readLimit time.Duration
}

func (c deadlineConn) Read(b []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.readLimit)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}
