package nfs4

import (
	"github.com/fujiwara/nfs4s3/internal/rpc"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func decodeVerifier(d *xdr.Decoder) (v verifier) {
	copy(v[:], d.Fixed(verifierSize))
	return v
}

func decodeStateid(d *xdr.Decoder) (s stateid) {
	s.seqid = d.Uint32()
	copy(s.other[:], d.Fixed(stateOtherSz))
	return s
}

func encodeStateid(e *xdr.Encoder, s stateid) {
	e.Uint32(s.seqid)
	e.Fixed(s.other[:])
}

func decodeSessionID(d *xdr.Decoder) (id sessionID) {
	copy(id[:], d.Fixed(sessionIDLen))
	return id
}

func decodeChannelAttrs(d *xdr.Decoder) (a channelAttrs) {
	a.headerPadSize = d.Uint32()
	a.maxRequestSize = d.Uint32()
	a.maxResponseSize = d.Uint32()
	a.maxResponseSizeCached = d.Uint32()
	a.maxOperations = d.Uint32()
	a.maxRequests = d.Uint32()
	n := d.Count(4)
	if n > 1 {
		d.Fail()
		return a
	}
	for range n {
		a.rdmaIRD = append(a.rdmaIRD, d.Uint32())
	}
	return a
}

func encodeChannelAttrs(e *xdr.Encoder, a channelAttrs) {
	e.Uint32(a.headerPadSize)
	e.Uint32(a.maxRequestSize)
	e.Uint32(a.maxResponseSize)
	e.Uint32(a.maxResponseSizeCached)
	e.Uint32(a.maxOperations)
	e.Uint32(a.maxRequests)
	e.Uint32(uint32(len(a.rdmaIRD)))
	for _, v := range a.rdmaIRD {
		e.Uint32(v)
	}
}

func (c *compound) opExchangeID() uint32 {
	d := c.d
	v := decodeVerifier(d)
	owner := string(d.Opaque(maxOpaque))
	flags := d.Uint32()
	protect := d.Uint32()
	if d.Err() != nil {
		return ErrBadxdr
	}
	if protect != sp4None {
		// State protection needs RPCSEC_GSS. Nothing after this is
		// decoded, because the request ends here.
		return ErrEncrAlgUnsupp
	}
	// The implementation ID of the client is of no use to the server.
	if n := d.Count(4); n > 1 {
		d.Fail()
	} else if n == 1 {
		d.Opaque(maxOpaque)
		d.Opaque(maxOpaque)
		d.Int64()
		d.Uint32()
	}
	if d.Err() != nil {
		return ErrBadxdr
	}
	if owner == "" {
		return ErrInval
	}
	// The server accepts the flags it knows and ignores the rest that
	// the protocol defines; it refuses bits outside of them.
	const knownFlags = 0x40070103
	if flags&^knownFlags != 0 {
		return ErrInval
	}

	t := c.state
	t.mu.Lock()
	defer t.mu.Unlock()
	conf := t.confirmed[owner]
	var cl *client
	replyFlags := uint32(exchgidFlagUseNonPNFS)
	switch {
	case flags&exchgidFlagUpdConfirmedRecA != 0:
		// An update of a confirmed client ID.
		switch {
		case conf == nil:
			return ErrNoent
		case conf.verifier != v:
			return ErrNotSame
		}
		cl = conf
		replyFlags |= exchgidFlagConfirmedR
	case conf != nil && conf.verifier == v:
		// The client asks for its client ID again.
		cl = conf
		replyFlags |= exchgidFlagConfirmedR
	default:
		// A new client, or one that has restarted. A restarted client
		// keeps its old client ID and state until it confirms the new
		// one with CREATE_SESSION.
		if old := t.unconfirmed[owner]; old != nil {
			t.removeClient(old)
		}
		cl = t.newClient(owner, v, c.cfg.Now())
		t.unconfirmed[owner] = cl
	}

	e := c.e
	e.Uint64(cl.id)
	e.Uint32(cl.seq)
	e.Uint32(replyFlags)
	e.Uint32(sp4None)
	e.Uint64(0) // minor ID of the server owner
	e.String(c.owner)
	e.String(c.owner) // server scope
	e.Uint32(0)       // no implementation ID
	return OK
}

func (c *compound) opCreateSession() uint32 {
	d := c.d
	clientID := d.Uint64()
	seq := d.Uint32()
	flags := d.Uint32()
	fore := decodeChannelAttrs(d)
	back := decodeChannelAttrs(d)
	d.Uint32() // callback program
	// The security parameters of the callback channel, which the server
	// never uses.
	n := d.Count(4)
	for range n {
		switch d.Uint32() {
		case rpc.AuthNone:
		case rpc.AuthSys:
			d.Uint32()
			d.Opaque(255)
			d.Uint32()
			d.Uint32()
			for range d.Count(4) {
				d.Uint32()
			}
		default:
			// RPCSEC_GSS, which the server does not offer.
			if d.Err() == nil {
				return ErrEncrAlgUnsupp
			}
		}
	}
	if d.Err() != nil {
		return ErrBadxdr
	}

	t := c.state
	t.mu.Lock()
	defer t.mu.Unlock()
	cl := t.clients[clientID]
	if cl == nil {
		return ErrStaleClientid
	}
	switch {
	case seq == cl.seq:
	case seq+1 == cl.seq && cl.createSessionReply != nil:
		// A retry: answer as before.
		c.e.Raw(cl.createSessionReply)
		return OK
	default:
		return ErrSeqMisordered
	}
	if fore.maxRequests == 0 || fore.maxOperations == 0 || fore.maxRequestSize < 1024 || fore.maxResponseSize < 1024 {
		return ErrToosmall
	}

	if !cl.confirmed {
		// This confirms the client ID. If it replaces one of the same
		// owner, the client has restarted and its old state goes.
		if old := t.confirmed[cl.owner]; old != nil {
			t.removeClient(old)
		}
		delete(t.unconfirmed, cl.owner)
		t.confirmed[cl.owner] = cl
		cl.confirmed = true
	}
	cl.lastSeen = c.cfg.Now()

	fore.headerPadSize = 0
	fore.maxRequestSize = min(fore.maxRequestSize, c.maxRequestSize())
	fore.maxResponseSize = min(fore.maxResponseSize, c.maxResponseSize())
	fore.maxResponseSizeCached = min(fore.maxResponseSizeCached, fore.maxResponseSize)
	fore.maxOperations = min(fore.maxOperations, maxOperations)
	fore.maxRequests = min(fore.maxRequests, c.cfg.Slots)
	fore.rdmaIRD = nil
	back.rdmaIRD = nil
	s := t.newSession(cl, fore)

	start := c.e.Len()
	e := c.e
	e.Fixed(s.id[:])
	e.Uint32(seq)
	// The server has no use for the backchannel, but lets the client
	// set it up on this connection.
	e.Uint32(flags & createSessionFlagConnBackChan)
	encodeChannelAttrs(e, fore)
	encodeChannelAttrs(e, back)
	cl.seq++
	cl.createSessionReply = append([]byte(nil), e.Bytes()[start:]...)
	return OK
}

func (c *compound) opDestroySession() uint32 {
	id := decodeSessionID(c.d)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	t := c.state
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[id]
	if s == nil {
		return ErrBadsession
	}
	t.removeSession(s)
	return OK
}

func (c *compound) opDestroyClientid() uint32 {
	id := c.d.Uint64()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	t := c.state
	t.mu.Lock()
	defer t.mu.Unlock()
	cl := t.clients[id]
	if cl == nil {
		return ErrStaleClientid
	}
	if len(cl.sessions) > 0 || len(cl.opens) > 0 {
		return ErrClientidBusy
	}
	t.removeClient(cl)
	return OK
}

func (c *compound) opBindConnToSession() uint32 {
	id := decodeSessionID(c.d)
	dir := c.d.Uint32()
	c.d.Bool() // RDMA mode
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	t := c.state
	t.mu.Lock()
	_, ok := t.sessions[id]
	t.mu.Unlock()
	if !ok {
		return ErrBadsession
	}
	// Any connection may be used for a session, so there is nothing to
	// record.
	c.e.Fixed(id[:])
	switch dir {
	case cdfc4Fore:
		c.e.Uint32(cdfs4Fore)
	case cdfc4Back, cdfc4ForeOrBoth, cdfc4BackOrBoth:
		c.e.Uint32(cdfs4Both)
	default:
		return ErrInval
	}
	c.e.Bool(false)
	return OK
}

func (c *compound) opSequence() uint32 {
	d := c.d
	id := decodeSessionID(d)
	seq := d.Uint32()
	slotID := d.Uint32()
	d.Uint32() // highest slot the client uses
	cacheThis := d.Bool()
	if d.Err() != nil {
		return ErrBadxdr
	}

	t := c.state
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[id]
	if s == nil {
		return ErrBadsession
	}
	if slotID >= uint32(len(s.slots)) {
		return ErrBadslot
	}
	if uint32(c.ops) > s.fore.maxOperations {
		return ErrTooManyOps
	}
	sl := &s.slots[slotID]
	switch {
	case sl.busy:
		// The request that uses the slot is still running.
		return ErrDelay
	case seq == sl.seq && sl.reply != nil:
		// A retry: answer as before.
		c.replay, c.replayed = sl.reply, true
		return ErrSeqMisordered
	case seq != sl.seq+1:
		return ErrSeqMisordered
	}
	sl.seq = seq
	sl.busy = true
	sl.reply = nil
	c.session, c.client, c.slot, c.cacheReply = s, s.client, sl, cacheThis
	// Every request renews the lease of the client.
	s.client.lastSeen = c.cfg.Now()

	e := c.e
	e.Fixed(id[:])
	e.Uint32(seq)
	e.Uint32(slotID)
	highest := uint32(len(s.slots) - 1)
	e.Uint32(highest)
	e.Uint32(highest)
	e.Uint32(0) // status flags
	c.sequenceEnd = e.Len()
	return OK
}

func (c *compound) opReclaimComplete() uint32 {
	c.d.Bool() // whether this is about one file system
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	// Nothing can be reclaimed, so there is nothing to complete.
	return OK
}
