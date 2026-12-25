package rpc

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/fujiwara/nfs4s3/xdr"
)

// Client is a minimal RPC client: one call at a time over one connection.
// The tests of the servers in this module use it.
type Client struct {
	Program uint32
	Version uint32
	Cred    Cred

	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
	xid  uint32
}

// Dial connects a client to a server.
func Dial(addr string, program, version uint32) (*Client, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	return NewClient(conn, program, version), nil
}

// NewClient returns a client on a connection that the caller made, such as
// one with TLS.
func NewClient(conn net.Conn, program, version uint32) *Client {
	return &Client{Program: program, Version: version, conn: conn, r: bufio.NewReader(conn), xid: 1}
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// CallError is a call the server did not execute.
type CallError struct {
	Denied bool   // rejected before execution, for example by authentication
	Stat   uint32 // reject_stat if Denied, accept_stat otherwise
}

func (e *CallError) Error() string {
	if e.Denied {
		return fmt.Sprintf("rpc: call denied (reject_stat %d)", e.Stat)
	}
	return fmt.Sprintf("rpc: call failed (accept_stat %d)", e.Stat)
}

// Call sends a call and returns the encoded result.
func (c *Client) Call(procedure uint32, args []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.xid++
	e := xdr.NewEncoder(make([]byte, 4, 128+len(args)))
	e.Uint32(c.xid)
	e.Uint32(msgCall)
	e.Uint32(rpcVersion)
	e.Uint32(c.Program)
	e.Uint32(c.Version)
	e.Uint32(procedure)
	e.Uint32(c.Cred.Flavor)
	switch c.Cred.Flavor {
	case AuthSys:
		body := xdr.NewEncoder(nil)
		body.Uint32(0)
		body.String(c.Cred.Machine)
		body.Uint32(c.Cred.UID)
		body.Uint32(c.Cred.GID)
		body.Uint32(uint32(len(c.Cred.GIDs)))
		for _, g := range c.Cred.GIDs {
			body.Uint32(g)
		}
		e.Opaque(body.Bytes())
	default:
		e.Uint32(0)
	}
	e.Uint32(AuthNone)
	e.Uint32(0)
	e.Raw(args)
	msg := e.Bytes()
	binary.BigEndian.PutUint32(msg, lastFragment|uint32(len(msg)-4))
	if _, err := c.conn.Write(msg); err != nil {
		return nil, err
	}

	record, err := readRecord(c.r, 64<<20)
	if err != nil {
		return nil, err
	}
	d := xdr.NewDecoder(record)
	if xid := d.Uint32(); xid != c.xid {
		return nil, fmt.Errorf("rpc: reply to call %d, want %d", xid, c.xid)
	}
	if d.Uint32() != msgReply {
		return nil, errors.New("rpc: not a reply")
	}
	if d.Uint32() != replyAccepted {
		return nil, &CallError{Denied: true, Stat: d.Uint32()}
	}
	d.Uint32()
	d.Opaque(maxAuthBytes)
	stat := d.Uint32()
	if d.Err() != nil {
		return nil, d.Err()
	}
	if AcceptStat(stat) != Success {
		return nil, &CallError{Stat: stat}
	}
	return d.Remaining(), nil
}
