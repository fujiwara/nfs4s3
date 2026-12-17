package vfs

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/internal/segment"
)

// record is a run of bytes of a file on its way into a segment.
type record struct {
	ino, off uint64
	data     []byte
}

// packed says where a record was stored.
type packed struct {
	segment segment.ID
	ref     segment.RecordRef
	// total is the number of data bytes in the whole segment, which
	// may hold records of other files too.
	total uint64
}

// packRequest is the records of one flush. Its fields are guarded by the
// lock of the packer.
type packRequest struct {
	out     []packed
	pending int
	err     error
	done    chan struct{}
}

type packItem struct {
	record
	req *packRequest
	idx int
}

// packer uploads the data of flushes as segments. This is the group commit
// of the data path: the records that are waiting when an uploader becomes
// free go into one segment, whichever files they belong to, so that many
// small flushes cost one request.
type packer struct {
	fs     *FS
	window time.Duration

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []*packItem
	closed bool

	// ctx ends the uploads when the packer is closed.
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

var errPackerClosed = errors.New("vfs: the file system is closed")

func newPacker(fs *FS, uploaders int, window time.Duration) *packer {
	p := &packer{fs: fs, window: window}
	p.cond = sync.NewCond(&p.mu)
	p.ctx, p.stop = context.WithCancel(context.Background())
	for range uploaders {
		p.wg.Go(p.run)
	}
	return p
}

// close fails what is still queued and waits for the uploaders.
func (p *packer) close() {
	p.mu.Lock()
	p.closed = true
	p.cond.Broadcast()
	p.mu.Unlock()
	p.stop()
	p.wg.Wait()
}

// pack stores the records in segments and returns where each of them went,
// after the segments have been uploaded.
func (p *packer) pack(ctx context.Context, records []record) ([]packed, error) {
	if len(records) == 0 {
		return nil, nil
	}
	req := &packRequest{
		out:     make([]packed, len(records)),
		pending: len(records),
		done:    make(chan struct{}),
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errPackerClosed
	}
	for i, r := range records {
		p.queue = append(p.queue, &packItem{record: r, req: req, idx: i})
	}
	p.cond.Broadcast()
	p.mu.Unlock()

	select {
	case <-req.done:
	case <-ctx.Done():
		// The records may still be uploaded; nothing will refer to them.
		return nil, ctx.Err()
	}
	if req.err != nil {
		return nil, req.err
	}
	return req.out, nil
}

// run is an uploader: it takes records off the queue, as many as fit into a
// segment, and uploads them.
func (p *packer) run() {
	for {
		p.mu.Lock()
		for len(p.queue) == 0 && !p.closed {
			p.cond.Wait()
		}
		if p.closed {
			for _, it := range p.queue {
				p.finish(it, errPackerClosed)
			}
			p.queue = nil
			p.mu.Unlock()
			return
		}
		if p.window > 0 {
			// Let more records arrive. Other uploaders may take
			// the queue meanwhile.
			p.mu.Unlock()
			select {
			case <-time.After(p.window):
			case <-p.ctx.Done():
			}
			p.mu.Lock()
		}
		var batch []*packItem
		var size int64
		for len(p.queue) > 0 && size < p.fs.opts.SegmentTargetSize {
			it := p.queue[0]
			p.queue[0] = nil
			p.queue = p.queue[1:]
			if it.req.err != nil {
				// Another part of the flush has failed already.
				p.finish(it, nil)
				continue
			}
			batch = append(batch, it)
			size += int64(len(it.data))
		}
		p.mu.Unlock()
		if len(batch) > 0 {
			p.upload(batch)
		}
	}
}

// finish records the outcome of one item. The caller holds the lock.
func (p *packer) finish(it *packItem, err error) {
	req := it.req
	if err != nil && req.err == nil {
		req.err = err
	}
	req.pending--
	if req.pending == 0 {
		close(req.done)
	}
}

func (p *packer) upload(batch []*packItem) {
	out := make([]packed, len(batch))
	err := func() error {
		w, err := segment.NewWriter(p.fs.opts.FSID)
		if err != nil {
			return err
		}
		// From here on the GC must not judge the segment by the
		// references it finds.
		p.fs.flights.created(w.ID())
		var total uint64
		for i, it := range batch {
			ref, err := w.Append(it.ino, it.off, it.data)
			if err != nil {
				return err
			}
			out[i] = packed{segment: w.ID(), ref: ref}
			total += uint64(ref.Length)
		}
		for i := range out {
			out[i].total = total
		}
		_, err = w.Upload(p.ctx, p.fs.objs)
		return err
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, it := range batch {
		if err == nil {
			it.req.out[it.idx] = out[i]
		}
		p.finish(it, err)
	}
}
