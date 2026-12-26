// Package rpc implements the server side of ONC RPC version 2 (RFC 5531)
// over TCP, with the AUTH_NONE and AUTH_SYS flavors.
package rpc

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fujiwara/nfs4s3/xdr"
)

// Authentication flavors.
const (
	AuthNone uint32 = 0
	AuthSys  uint32 = 1
)

const (
	rpcVersion = 2

	msgCall  = 0
	msgReply = 1

	replyAccepted = 0
	replyDenied   = 1

	rejectRPCMismatch = 0
	rejectAuthError   = 1

	authBadCred  = 1
	authTooWeak  = 5
	maxAuthBytes = 400

	lastFragment = 1 << 31
)

// AcceptStat is the status of a call that passed authentication.
type AcceptStat uint32

const (
	Success      AcceptStat = 0
	ProgUnavail  AcceptStat = 1
	ProgMismatch AcceptStat = 2
	ProcUnavail  AcceptStat = 3
	GarbageArgs  AcceptStat = 4
	SystemErr    AcceptStat = 5
)

// Cred is the credential of a call.
type Cred struct {
	Flavor uint32
	// Of AUTH_SYS.
	Machine string
	UID     uint32
	GID     uint32
	GIDs    []uint32
}

// Call is one remote procedure call.
type Call struct {
	XID       uint32
	Procedure uint32
	Cred      Cred
	// Args is the encoded arguments. It is only valid until the handler
	// returns.
	Args []byte
	// Conn identifies the connection the call arrived on.
	Conn uint64
}

// Handler executes a call and returns the encoded result. With a status
// other than Success the result is ignored.
type Handler func(ctx context.Context, call *Call) ([]byte, AcceptStat)

// Server serves one version of one RPC program.
type Server struct {
	Program uint32
	Version uint32
	Handler Handler

	// MaxRecordSize is the largest call the server reads. A connection
	// that sends a larger one is closed.
	MaxRecordSize int
	// MaxConcurrent is the number of calls of one connection that run at
	// the same time. The server stops reading from a connection that has
	// this many calls in progress.
	MaxConcurrent int

	// DrainTimeout is how long the calls in progress get to finish, and
	// to be answered, after the context of Serve is done. The server
	// reads no more calls then. A client whose call was executed gets its
	// reply that way and does not send the call again to the next server.
	// After the timeout, or with 0 at once, the calls are canceled and
	// the connections are closed.
	DrainTimeout time.Duration

	// LoneCallTimeout is how long a call that arrived alone holds up the
	// reading of its connection at most; it is looked at that often, so
	// it can be twice as long. 0 is 2 ms. With a negative value every
	// call has a goroutine of its own from the start.
	LoneCallTimeout time.Duration

	// OnConnect, if set, is called with a new connection before its
	// first call is read. With an error the connection is closed. The
	// connection is also closed, under it, when the server stops.
	OnConnect func(conn uint64, c net.Conn) error
	// OnDisconnect, if set, is called when a connection has closed and
	// its calls have finished. It is not called for a connection that
	// OnConnect refused.
	OnDisconnect func(conn uint64)

	Logger *slog.Logger

	nextConn atomic.Uint64
	watch    watch
}

// loneCall is the call of a connection that the reader of the connection
// answers itself.
type loneCall struct {
	// turn is odd while such a call is under way and the reading of the
	// connection has not been taken over. Each call has its own number.
	turn atomic.Uint64
	// seen is the turn that the watch found at its last look.
	seen uint64
	// read reads the connection on. Set before a turn begins.
	read func()
}

// watch finds the lone calls that take long, and lets another goroutine
// read their connections on.
//
// It looks at them on a timer of its own instead of one per call: setting a
// timer wakes a thread as starting a goroutine does. While no connection
// has had a lone call for some time it sleeps, and the next call wakes it.
type watch struct {
	mu      sync.Mutex
	calls   map[*loneCall]struct{}
	running bool
	// busy says that a lone call began since the watch last looked.
	busy atomic.Bool
}

// idleLooks is after how many looks without a lone call the watch sleeps.
const idleLooks = 500

// begin notes that the reader of a connection answers a call itself, and
// returns the number of that turn. read is what reads the connection on,
// and interval how often the watch looks.
func (w *watch) begin(c *loneCall, read func(), interval time.Duration) uint64 {
	if c.read == nil {
		c.read = read
		w.mu.Lock()
		if w.calls == nil {
			w.calls = make(map[*loneCall]struct{})
		}
		w.calls[c] = struct{}{}
		w.mu.Unlock()
	}
	turn := c.turn.Add(1)
	if !w.busy.Swap(true) {
		w.mu.Lock()
		if !w.running {
			w.running = true
			go w.run(interval)
		}
		w.mu.Unlock()
	}
	return turn
}

// end ends the turn. It says whether the caller still reads the connection:
// not when the watch has given that to another goroutine meanwhile.
func (w *watch) end(c *loneCall, turn uint64) bool {
	return c.turn.CompareAndSwap(turn, turn+1)
}

func (w *watch) forget(c *loneCall) {
	w.mu.Lock()
	delete(w.calls, c)
	w.mu.Unlock()
}

func (w *watch) run(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for idle := 0; ; {
		<-ticker.C
		if w.busy.Swap(false) {
			idle = 0
		} else {
			idle++
		}
		w.mu.Lock()
		if idle >= idleLooks && !w.busy.Load() {
			// A call that begins from here on finds busy unset
			// and waits for the lock.
			w.running = false
			w.mu.Unlock()
			return
		}
		for c := range w.calls {
			turn := c.turn.Load()
			if turn%2 == 0 {
				continue
			}
			if turn != c.seen {
				// It began since the last look: it gets until
				// the next one.
				c.seen = turn
				idle = 0
				continue
			}
			if c.turn.CompareAndSwap(turn, turn+1) {
				go c.read()
			}
		}
		w.mu.Unlock()
	}
}

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// Serve accepts connections until the context is done or the listener
// fails, and returns when all connections have finished, which calls in
// progress hold up for no longer than DrainTimeout. It closes the listener.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Go(func() { s.serveConn(ctx, c) })
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	id := s.nextConn.Add(1)
	log := s.logger().With("remote", c.RemoteAddr().String())
	if s.OnConnect != nil {
		// OnConnect may read from the connection. When the server
		// stops meanwhile, closing the connection ends that.
		stop := context.AfterFunc(ctx, func() { c.Close() })
		err := s.OnConnect(id, c)
		if !stop() {
			c.Close()
			return
		}
		if err != nil {
			log.Warn("refusing connection", "error", err)
			c.Close()
			return
		}
	}
	log.Debug("connection opened")
	// The calls outlive the context of the server by the time they get
	// to finish.
	callCtx, cancelCalls := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCalls()
	closed := make(chan struct{})
	defer close(closed)
	stop := context.AfterFunc(ctx, func() {
		if s.DrainTimeout > 0 {
			// Ends the read of the next call. The calls in progress
			// still write their replies.
			c.SetReadDeadline(time.Now())
			timer := time.NewTimer(s.DrainTimeout)
			defer timer.Stop()
			select {
			case <-closed:
				return
			case <-timer.C:
				log.Warn("calls did not finish in time, closing connection", "timeout", s.DrainTimeout)
			}
		}
		cancelCalls()
		c.Close()
	})
	defer stop()

	maxRecord := s.MaxRecordSize
	if maxRecord <= 0 {
		maxRecord = 1 << 20
	}
	concurrent := s.MaxConcurrent
	if concurrent <= 0 {
		concurrent = 64
	}
	var (
		wg      sync.WaitGroup
		writeMu sync.Mutex
		slots   = make(chan struct{}, concurrent)
		r       = bufio.NewReaderSize(c, 64<<10)
	)
	write := func(reply []byte) {
		// The first four bytes of a reply are reserved for the record
		// mark.
		binary.BigEndian.PutUint32(reply, lastFragment|uint32(len(reply)-4))
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := c.Write(reply); err != nil {
			// The reader notices as well and ends the connection.
			c.Close()
		}
	}
	call := func(record []byte) {
		defer func() { <-slots }()
		if reply := s.handle(callCtx, id, record); reply != nil {
			write(reply)
		}
	}
	// One goroutine at a time reads the connection. read is that
	// goroutine. It returns when the reading has ended, which closes
	// ended, or when another goroutine has taken the reading over.
	ended := make(chan struct{})
	lone := &loneCall{}
	var read func()
	read = func() {
		for {
			record, err := readRecord(r, maxRecord)
			if err != nil {
				if !errors.Is(err, io.EOF) && ctx.Err() == nil {
					log.Warn("closing connection", "error", err)
				}
				close(ended)
				return
			}
			slots <- struct{}{}
			if r.Buffered() > 0 || s.LoneCallTimeout < 0 {
				// More calls have arrived: they run side by side.
				wg.Go(func() { call(record) })
				continue
			}
			// A call that came alone is answered by the goroutine
			// that read it: starting another one for it wakes a
			// thread, which takes longer than the call when it is
			// answered from memory. When the call takes long, the
			// watch starts a goroutine that reads on, so that the
			// calls behind it do not wait for it.
			wg.Add(1)
			turn := s.watch.begin(lone, read, cmp.Or(s.LoneCallTimeout, 2*time.Millisecond))
			call(record)
			replaced := !s.watch.end(lone, turn)
			wg.Done()
			if replaced {
				return
			}
		}
	}
	read()
	<-ended
	s.watch.forget(lone)
	if ctx.Err() == nil || s.DrainTimeout <= 0 {
		// The client is gone, or broke the protocol.
		c.Close()
	}
	wg.Wait()
	c.Close()
	if s.OnDisconnect != nil {
		s.OnDisconnect(id)
	}
	log.Debug("connection closed")
}

// readRecord reads one record, which may come in several fragments.
func readRecord(r io.Reader, maxSize int) ([]byte, error) {
	var record []byte
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if len(record) > 0 && errors.Is(err, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		mark := binary.BigEndian.Uint32(hdr[:])
		n := int(mark &^ lastFragment)
		if n > maxSize-len(record) {
			return nil, fmt.Errorf("rpc: record exceeds %d bytes", maxSize)
		}
		start := len(record)
		record = append(record, make([]byte, n)...)
		if _, err := io.ReadFull(r, record[start:]); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if mark&lastFragment != 0 {
			return record, nil
		}
	}
}

// handle executes the call in a record and returns the reply, with four
// bytes in front for the record mark. It returns nil for a record that is
// not a call, which gets no reply.
func (s *Server) handle(ctx context.Context, conn uint64, record []byte) []byte {
	d := xdr.NewDecoder(record)
	xid := d.Uint32()
	if d.Uint32() != msgCall || d.Err() != nil {
		return nil
	}
	e := xdr.NewEncoder(make([]byte, 4, 256))
	e.Uint32(xid)
	e.Uint32(msgReply)

	version := d.Uint32()
	program := d.Uint32()
	progVersion := d.Uint32()
	call := &Call{XID: xid, Conn: conn}
	call.Procedure = d.Uint32()
	call.Cred.Flavor = d.Uint32()
	credBody := d.Opaque(maxAuthBytes)
	d.Uint32() // flavor of the verifier
	d.Opaque(maxAuthBytes)
	if d.Err() != nil {
		// Not even the header can be decoded; there is no status for
		// that before authentication, so reject the credential.
		return denyAuth(e, authBadCred)
	}
	if version != rpcVersion {
		e.Uint32(replyDenied)
		e.Uint32(rejectRPCMismatch)
		e.Uint32(rpcVersion)
		e.Uint32(rpcVersion)
		return e.Bytes()
	}
	switch call.Cred.Flavor {
	case AuthNone:
	case AuthSys:
		c := xdr.NewDecoder(credBody)
		c.Uint32() // stamp
		call.Cred.Machine = c.String(255)
		call.Cred.UID = c.Uint32()
		call.Cred.GID = c.Uint32()
		n := c.Count(4)
		if n > 16 {
			c.Fail()
		}
		for range n {
			call.Cred.GIDs = append(call.Cred.GIDs, c.Uint32())
		}
		if c.Err() != nil || len(c.Remaining()) != 0 {
			return denyAuth(e, authBadCred)
		}
	default:
		return denyAuth(e, authTooWeak)
	}

	e.Uint32(replyAccepted)
	e.Uint32(AuthNone) // verifier
	e.Uint32(0)
	switch {
	case program != s.Program:
		e.Uint32(uint32(ProgUnavail))
		return e.Bytes()
	case progVersion != s.Version:
		e.Uint32(uint32(ProgMismatch))
		e.Uint32(s.Version)
		e.Uint32(s.Version)
		return e.Bytes()
	}
	call.Args = d.Remaining()
	result, stat := s.handler(ctx, call)
	e.Uint32(uint32(stat))
	if stat == Success {
		e.Raw(result)
	}
	return e.Bytes()
}

func (s *Server) handler(ctx context.Context, call *Call) (result []byte, stat AcceptStat) {
	defer func() {
		if r := recover(); r != nil {
			s.logger().Error("panic in an RPC handler", "panic", r, "procedure", call.Procedure)
			result, stat = nil, SystemErr
		}
	}()
	return s.Handler(ctx, call)
}

func denyAuth(e *xdr.Encoder, why uint32) []byte {
	e.Uint32(replyDenied)
	e.Uint32(rejectAuthError)
	e.Uint32(why)
	return e.Bytes()
}
