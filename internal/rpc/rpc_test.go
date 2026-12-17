package rpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/xdr"
)

const (
	testProgram = 100003
	testVersion = 4
)

// startServer runs a server whose procedure 1 echoes its arguments behind
// the UID of the caller, procedure 2 panics, and procedure 3 blocks until
// the test ends.
func startServer(t *testing.T, modify ...func(*Server)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	s := &Server{Program: testProgram, Version: testVersion}
	s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) {
		switch call.Procedure {
		case 0:
			return nil, Success
		case 1:
			e := xdr.NewEncoder(nil)
			e.Uint32(call.Cred.UID)
			e.Uint32(uint32(len(call.Cred.GIDs)))
			e.Raw(call.Args)
			return e.Bytes(), Success
		case 2:
			panic("boom")
		case 3:
			select {
			case <-block:
			case <-ctx.Done():
			}
			return nil, Success
		}
		return nil, ProcUnavail
	}
	for _, fn := range modify {
		fn(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	t.Cleanup(func() {
		close(block)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return")
		}
	})
	return l.Addr().String()
}

func dial(t *testing.T, addr string) *Client {
	t.Helper()
	c, err := Dial(addr, testProgram, testVersion)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestCall(t *testing.T) {
	addr := startServer(t)
	c := dial(t, addr)
	if res, err := c.Call(0, nil); err != nil || len(res) != 0 {
		t.Errorf("NULL = %v, %v", res, err)
	}
	c.Cred = Cred{Flavor: AuthSys, Machine: "client", UID: 1000, GID: 100, GIDs: []uint32{1, 2, 3}}
	args := bytes.Repeat([]byte{0xab}, 300_000)
	res, err := c.Call(1, args)
	if err != nil {
		t.Fatal(err)
	}
	d := xdr.NewDecoder(res)
	if uid, gids := d.Uint32(), d.Uint32(); uid != 1000 || gids != 3 {
		t.Errorf("uid = %d with %d groups", uid, gids)
	}
	if !bytes.Equal(d.Remaining(), args) {
		t.Error("the arguments came back changed")
	}

	var callErr *CallError
	if _, err := c.Call(9, nil); !errors.As(err, &callErr) || callErr.Denied || callErr.Stat != uint32(ProcUnavail) {
		t.Errorf("unknown procedure: %v", err)
	}
	// A panic fails the call, not the server.
	if _, err := c.Call(2, nil); !errors.As(err, &callErr) || callErr.Stat != uint32(SystemErr) {
		t.Errorf("panicking procedure: %v", err)
	}
	if _, err := c.Call(0, nil); err != nil {
		t.Errorf("call after a panic: %v", err)
	}

	c.Program = 100005
	if _, err := c.Call(0, nil); !errors.As(err, &callErr) || callErr.Stat != uint32(ProgUnavail) {
		t.Errorf("unknown program: %v", err)
	}
	c.Program, c.Version = testProgram, 3
	if _, err := c.Call(0, nil); !errors.As(err, &callErr) || callErr.Stat != uint32(ProgMismatch) {
		t.Errorf("unknown version: %v", err)
	}
	c.Version = testVersion
	c.Cred = Cred{Flavor: 6} // RPCSEC_GSS
	if _, err := c.Call(0, nil); !errors.As(err, &callErr) || !callErr.Denied || callErr.Stat != rejectAuthError {
		t.Errorf("unsupported flavor: %v", err)
	}
	c.Cred = Cred{Flavor: AuthSys, GIDs: make([]uint32, 17)}
	if _, err := c.Call(0, nil); !errors.As(err, &callErr) || !callErr.Denied {
		t.Errorf("too many groups: %v", err)
	}
}

// rawCall sends a call as the given fragments and returns the reply record.
func rawCall(t *testing.T, conn net.Conn, fragments ...[]byte) []byte {
	t.Helper()
	for i, f := range fragments {
		mark := uint32(len(f))
		if i == len(fragments)-1 {
			mark |= lastFragment
		}
		if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, mark), f...)); err != nil {
			t.Fatal(err)
		}
	}
	record, err := readRecord(conn, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func callHeader(xid, version, procedure uint32) []byte {
	e := xdr.NewEncoder(nil)
	e.Uint32(xid)
	e.Uint32(msgCall)
	e.Uint32(version)
	e.Uint32(testProgram)
	e.Uint32(testVersion)
	e.Uint32(procedure)
	e.Uint32(AuthNone)
	e.Uint32(0)
	e.Uint32(AuthNone)
	e.Uint32(0)
	return e.Bytes()
}

func TestFragmentsAndPipelining(t *testing.T) {
	addr := startServer(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// A call split into fragments, some of them empty.
	msg := append(callHeader(7, rpcVersion, 1), 1, 2, 3, 4)
	reply := rawCall(t, conn, msg[:5], nil, msg[5:30], msg[30:])
	if xid := binary.BigEndian.Uint32(reply); xid != 7 {
		t.Errorf("xid = %d", xid)
	}
	if !bytes.HasSuffix(reply, []byte{1, 2, 3, 4}) {
		t.Errorf("reply = %x", reply)
	}

	// A wrong RPC version is denied.
	reply = rawCall(t, conn, callHeader(8, 3, 0))
	d := xdr.NewDecoder(reply)
	if d.Uint32() != 8 || d.Uint32() != msgReply || d.Uint32() != replyDenied || d.Uint32() != rejectRPCMismatch {
		t.Errorf("reply to RPC version 3 = %x", reply)
	}

	// A slow call does not hold up the calls behind it.
	var pipeline []byte
	for _, call := range [][]byte{callHeader(100, rpcVersion, 3), callHeader(101, rpcVersion, 0), callHeader(102, rpcVersion, 0)} {
		pipeline = binary.BigEndian.AppendUint32(pipeline, lastFragment|uint32(len(call)))
		pipeline = append(pipeline, call...)
	}
	if _, err := conn.Write(pipeline); err != nil {
		t.Fatal(err)
	}
	var xids []uint32
	for range 2 {
		record, err := readRecord(conn, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		xids = append(xids, binary.BigEndian.Uint32(record))
	}
	slices.Sort(xids)
	if !slices.Equal(xids, []uint32{101, 102}) {
		t.Errorf("replies to calls %v, want 101 and 102", xids)
	}

	// A reply message and garbage get no answer.
	e := xdr.NewEncoder(nil)
	e.Uint32(55)
	e.Uint32(msgReply)
	if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, lastFragment|8), e.Bytes()...)); err != nil {
		t.Fatal(err)
	}
	reply = rawCall(t, conn, callHeader(103, rpcVersion, 0))
	if xid := binary.BigEndian.Uint32(reply); xid != 103 {
		t.Errorf("xid = %d, want 103", xid)
	}
}

func TestRecordLimit(t *testing.T) {
	addr := startServer(t, func(s *Server) { s.MaxRecordSize = 1000 })
	for name, send := range map[string][]byte{
		"one fragment":  binary.BigEndian.AppendUint32(nil, lastFragment|1001),
		"two fragments": append(append(binary.BigEndian.AppendUint32(nil, 600), make([]byte, 600)...), binary.BigEndian.AppendUint32(nil, lastFragment|401)...),
	} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(send); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("%s: read after an oversized record: %v, want the connection closed", name, err)
		}
		conn.Close()
	}
}

func TestConcurrentConnections(t *testing.T) {
	var mu sync.Mutex
	closed := make(map[uint64]bool)
	addr := startServer(t, func(s *Server) {
		s.MaxConcurrent = 2
		s.OnDisconnect = func(conn uint64) {
			mu.Lock()
			closed[conn] = true
			mu.Unlock()
		}
	})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			c, err := Dial(addr, testProgram, testVersion)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			for j := range 50 {
				args := binary.BigEndian.AppendUint32(nil, uint32(i*1000+j))
				res, err := c.Call(1, args)
				if err != nil || !bytes.HasSuffix(res, args) {
					t.Errorf("call = %x, %v", res, err)
					return
				}
			}
		})
	}
	wg.Wait()
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(closed)
		mu.Unlock()
		if n == 8 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections reported closed, want 8", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A server that stops lets the calls in progress finish and answers them,
// for as long as DrainTimeout allows, and takes no new ones.
func TestDrain(t *testing.T) {
	for _, c := range []struct {
		name    string
		timeout time.Duration
		answer  bool // the call finishes within the timeout
	}{
		{"calls finish", 10 * time.Second, true},
		{"calls take too long", 50 * time.Millisecond, false},
		{"no draining", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{}, 2)
			finish := make(chan struct{})
			canceled := make(chan struct{}, 2)
			s := &Server{Program: testProgram, Version: testVersion, DrainTimeout: c.timeout}
			s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) {
				started <- struct{}{}
				select {
				case <-finish:
					return []byte("done"), Success
				case <-ctx.Done():
					canceled <- struct{}{}
					return nil, SystemErr
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			served := make(chan error, 1)
			go func() { served <- s.Serve(ctx, l) }()

			client := dial(t, l.Addr().String())
			type result struct {
				res []byte
				err error
			}
			results := make(chan result, 1)
			go func() {
				res, err := client.Call(1, nil)
				results <- result{res, err}
			}()
			<-started
			cancel()
			if c.answer {
				// The call still runs after the server was told to stop.
				select {
				case <-canceled:
					t.Fatal("the call was canceled")
				case err := <-served:
					t.Fatalf("Serve returned with a call in progress: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				// Another client is not served.
				if other, err := Dial(l.Addr().String(), testProgram, testVersion); err == nil {
					other.Close()
					t.Error("a stopping server accepted a connection")
				}
				close(finish)
				if r := <-results; r.err != nil || string(r.res) != "done" {
					t.Errorf("the call in progress: %q, %v", r.res, r.err)
				}
			} else {
				select {
				case <-canceled:
				case <-time.After(10 * time.Second):
					t.Fatal("the call was not canceled")
				}
				if r := <-results; r.err == nil {
					t.Errorf("the call in progress was answered: %q", r.res)
				}
			}
			select {
			case err := <-served:
				if err != nil {
					t.Errorf("Serve: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Serve did not return")
			}
			// The connection is closed in the end.
			if _, err := client.Call(0, nil); err == nil {
				t.Error("a call after the server stopped was answered")
			}
		})
	}
}

func FuzzHandle(f *testing.F) {
	f.Add(callHeader(1, rpcVersion, 1))
	f.Add(append(callHeader(1, rpcVersion, 1), 1, 2, 3, 4))
	s := &Server{Program: testProgram, Version: testVersion}
	s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) { return call.Args, Success }
	f.Fuzz(func(t *testing.T, record []byte) {
		reply := s.handle(context.Background(), 1, record)
		if reply != nil && len(reply) < 12 {
			t.Errorf("reply of %d bytes", len(reply))
		}
	})
}
