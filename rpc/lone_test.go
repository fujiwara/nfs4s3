package rpc

import (
	"context"
	"encoding/binary"
	"math/rand/v2"
	"net"
	"testing"
	"time"
)

// sendCall writes one call, whole.
func sendCall(t *testing.T, conn net.Conn, xid, procedure uint32) {
	t.Helper()
	call := callHeader(xid, rpcVersion, procedure)
	if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, lastFragment|uint32(len(call))), call...)); err != nil {
		t.Fatal(err)
	}
}

// wantReply reads the next reply, which must be the one to the call xid.
func wantReply(t *testing.T, conn net.Conn, xid uint32) {
	t.Helper()
	// Ends a test that hangs.
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	record, err := readRecord(conn, 1<<20)
	if err != nil {
		t.Fatalf("no reply to call %d: %v", xid, err)
	}
	if got := binary.BigEndian.Uint32(record); got != xid {
		t.Fatalf("reply to call %d, want %d", got, xid)
	}
}

// A call that arrives alone is answered by the goroutine that reads the
// connection. When it takes long, the calls that arrive behind it are read
// and answered all the same.
func TestLoneCallThatTakesLong(t *testing.T) {
	entered := make(chan uint32, 16)
	addr := startServer(t, func(s *Server) {
		handler := s.Handler
		s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) {
			if call.Procedure == 3 {
				entered <- call.XID
			}
			return handler(ctx, call)
		}
	})
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	xid := uint32(1)
	// More than once: the goroutine that reads is another one each time.
	for range 5 {
		// Calls that are answered at once, one after the other.
		for range 3 {
			sendCall(t, conn, xid, 0)
			wantReply(t, conn, xid)
			xid++
		}
		// One that is not answered before the test ends. Nothing is
		// sent behind it until the server is at it, so it came alone.
		sendCall(t, conn, xid, 3)
		if got := <-entered; got != xid {
			t.Fatalf("the server is at call %d, want %d", got, xid)
		}
		xid++
		sendCall(t, conn, xid, 0)
		wantReply(t, conn, xid)
		xid++
	}
}

// The reading of a connection is given away while the call that held it up
// ends: one of the two reads on, and no call is lost or read twice.
func TestLoneCallsThatTakeAsLongAsTheWatchWaits(t *testing.T) {
	const interval = 50 * time.Microsecond
	addr := startServer(t, func(s *Server) {
		s.LoneCallTimeout = interval
		handler := s.Handler
		s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) {
			time.Sleep(time.Duration(rand.Int64N(int64(3 * interval))))
			return handler(ctx, call)
		}
	})
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for xid := uint32(1); xid <= 3000; xid++ {
		sendCall(t, conn, xid, 0)
		if xid%7 == 0 {
			// Two calls under way.
			xid++
			sendCall(t, conn, xid, 0)
			conn.SetReadDeadline(time.Now().Add(30 * time.Second))
			var got [2]uint32
			for i := range got {
				record, err := readRecord(conn, 1<<20)
				if err != nil {
					t.Fatalf("no reply to call %d: %v", xid, err)
				}
				got[i] = binary.BigEndian.Uint32(record)
			}
			if got != [2]uint32{xid - 1, xid} && got != [2]uint32{xid, xid - 1} {
				t.Fatalf("replies to calls %v, want %d and %d", got, xid-1, xid)
			}
			continue
		}
		wantReply(t, conn, xid)
	}
}

// The watch sleeps while no call arrives alone, and the next one wakes it.
func TestWatchSleepsAndWakes(t *testing.T) {
	var server *Server
	entered := make(chan struct{}, 1)
	addr := startServer(t, func(s *Server) {
		server = s
		s.LoneCallTimeout = time.Millisecond
		handler := s.Handler
		s.Handler = func(ctx context.Context, call *Call) ([]byte, AcceptStat) {
			if call.Procedure == 3 {
				entered <- struct{}{}
			}
			return handler(ctx, call)
		}
	})
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	running := func() bool {
		server.watch.mu.Lock()
		defer server.watch.mu.Unlock()
		return server.watch.running
	}
	if running() {
		t.Error("the watch runs before any call")
	}
	sendCall(t, conn, 1, 0)
	wantReply(t, conn, 1)
	if !running() {
		t.Error("the watch does not run after a call that came alone")
	}
	deadline := time.Now().Add(time.Minute)
	for running() {
		if time.Now().After(deadline) {
			t.Fatal("the watch still runs a minute after the last call")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// It is there again for a call that takes long.
	sendCall(t, conn, 2, 3)
	<-entered
	sendCall(t, conn, 3, 0)
	wantReply(t, conn, 3)
}
