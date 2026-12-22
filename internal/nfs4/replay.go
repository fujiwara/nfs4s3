package nfs4

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// Requests that must not be carried out twice.
//
// A client that gets no reply sends its request again, with the session,
// slot and sequence ID it had. While the server runs, the reply cache of
// the slot answers it. After a restart the session is gone, the client is
// told so, makes a new one and sends the request as a new one: a REMOVE,
// RENAME, LINK or CREATE that the earlier instance had committed would be
// carried out a second time.
//
// So these operations store their result in the commit of their change
// (vfs.Once), under the session, the slot and their position in the
// request, tagged with the sequence ID and a digest of the request. The
// next instance reads what is stored when it starts. A request for a
// session it does not know that matches a stored result is carried out
// again, as a replay: the operations that have a result stored return it
// and do nothing, the others (PUTFH, GETATTR and the like, or an operation
// that had not got as far as its commit) run as usual. Every other request
// for an unknown session gets NFS4ERR_BADSESSION, as before.
//
// That is less than a persistent session (RFC 8881, 2.10.6.5): the session
// does not outlive the server, only the answers to the requests that would
// do harm a second time do. An operation that failed stores nothing: it
// changed nothing, and its client was told nothing, so it runs again.
// tla/Replay.tla is a model of this.

// requestTag tells a request from the others that used its slot: its
// sequence ID and a digest of the encoded request, without the one field
// that differs when a client sends a request again.
type requestTag [4 + 16]byte

const onceIDSize = sessionIDLen + 4 + 4

// requestTag returns the tag of the request. It needs the arguments of
// SEQUENCE.
func (c *compound) requestTag() requestTag {
	if !c.hasTag {
		binary.BigEndian.PutUint32(c.tag[:], c.seq)
		// The Linux client encodes a request again when it sends it
		// again, with the highest slot it uses at that time.
		h := sha256.New()
		h.Write(c.args[:c.highestAt])
		h.Write(c.args[c.highestAt+4:])
		copy(c.tag[4:], h.Sum(nil))
		c.hasTag = true
	}
	return c.tag
}

// onceCtx returns the context for an operation that must not be carried out
// twice: it names the operation, so that the VFS stores its result with its
// change, and looks for one in a replay.
func (c *compound) onceCtx() context.Context {
	if c.slot == nil && !c.replaying {
		return c.ctx
	}
	id := make([]byte, 0, onceIDSize)
	id = append(id, c.sessionID[:]...)
	id = binary.BigEndian.AppendUint32(id, c.slotID)
	id = binary.BigEndian.AppendUint32(id, uint32(c.index))
	tag := c.requestTag()
	return vfs.WithOnce(c.ctx, vfs.Once{ID: id, Tag: tag[:], Replay: c.replaying})
}

// replayable is the operations a replay may hold: those that need nothing
// of the client, whose state is gone.
var replayable = map[uint32]bool{
	opPutrootfh: true, opPutfh: true, opGetfh: true, opSavefh: true, opRestorefh: true,
	opLookup: true, opLookupp: true, opGetattr: true, opAccess: true,
	opSecinfo: true, opSecinfoNoName: true, opReaddir: true, opReadlink: true, opOpenattr: true,
	opVerify: true, opNverify: true,
	opCreate: true, opRemove: true, opRename: true, opLink: true,
	opGetxattr: true, opSetxattr: true, opListxattrs: true, opRemovexattr: true,
}

// loadReplays reads the stored results of the sessions of earlier instances.
// Their clients have twice the lease time to send a request again; who
// comes later has lost its state anyway.
func (s *Server) loadReplays(ctx context.Context) error {
	records, err := s.fs.OnceRecords(ctx)
	if err != nil {
		return fmt.Errorf("reading the results of requests: %w", err)
	}
	if len(records) == 0 {
		return nil
	}
	dead := make(map[sessionID]map[uint32][]requestTag)
	for _, r := range records {
		var tag requestTag
		if len(r.ID) != onceIDSize || len(r.Tag) != len(tag) {
			return fmt.Errorf("the result of a request has an ID of %d bytes and a tag of %d", len(r.ID), len(r.Tag))
		}
		var id sessionID
		copy(id[:], r.ID)
		slot := binary.BigEndian.Uint32(r.ID[sessionIDLen:])
		copy(tag[:], r.Tag)
		if dead[id] == nil {
			dead[id] = make(map[uint32][]requestTag)
		}
		dead[id][slot] = append(dead[id][slot], tag)
	}
	s.state.mu.Lock()
	s.state.dead = dead
	s.state.deadUntil = s.cfg.Now().Add(2 * s.cfg.LeaseTime)
	s.state.mu.Unlock()
	s.log.Info("requests of earlier sessions can be answered again", "sessions", len(dead), "results", len(records))
	return nil
}

// forgetSessions deletes the stored results of sessions whose requests
// cannot come again.
func (s *Server) forgetSessions(ctx context.Context, ids []sessionID) {
	if len(ids) == 0 {
		return
	}
	prefixes := make([][]byte, len(ids))
	for i := range ids {
		prefixes[i] = ids[i][:]
	}
	if err := s.fs.DeleteOnceRecords(ctx, prefixes...); err != nil {
		// They are found again, and deleted, after the next start.
		s.storeFailed("failed to delete the results of requests", err)
	}
}
