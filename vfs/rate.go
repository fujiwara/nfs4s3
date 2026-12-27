package vfs

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Rates. Besides how much a subject may hold, its limits say how fast it
// may go: bytes read in a second, bytes written in a second, and operations
// in a second. An operation that would go faster is not refused. It waits,
// before the file system takes any lock for it, so that nobody else waits
// with it.
//
// A rate counts for whoever asks: the file system as a whole, the user and
// the group of the credentials of the call. That is unlike the bytes and
// the inodes of a quota, which count for the owners of the files.
//
// Each rate of a subject is a bucket that fills at the rate, up to what a
// second gives, and that an operation draws from. An operation waits until
// the buckets it draws from are not in debt and then draws, whatever it
// costs: one that costs more than a bucket holds passes and leaves a debt
// for those after it. What a read costs is known when it is done, so a read
// draws afterwards.
//
// The buckets are in memory. A server that starts has them full.

// rateKind is one of the rates of a subject.
type rateKind byte

const (
	rateOps rateKind = iota
	rateRead
	rateWrite
)

type rateKey struct {
	subject Subject
	kind    rateKind
}

// bucket is what a subject has left of one rate. tokens is negative while
// it is in debt.
type rateBucket struct {
	tokens float64
	at     time.Time
}

// draw takes cost out of the bucket, which fills at rate, and returns how
// long it takes until the debt that was there before is paid.
func (b *rateBucket) draw(now time.Time, rate uint64, cost float64) time.Duration {
	per := float64(rate)
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens += elapsed.Seconds() * per
	}
	// No more than a second gives, of the rate as it is now.
	b.tokens = min(b.tokens, per)
	b.at = now
	var wait time.Duration
	if b.tokens < 0 {
		wait = time.Duration(-b.tokens / per * float64(time.Second))
	}
	b.tokens -= cost
	return wait
}

// pacer keeps the buckets of an open file system.
type pacer struct {
	mu      sync.Mutex
	buckets map[rateKey]*rateBucket

	// sleep waits, or returns the error of a context that ended.
	sleep func(ctx context.Context, d time.Duration) error

	waits  atomic.Uint64
	waited atomic.Int64 // nanoseconds
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	// A nil channel is never ready.
	interrupt, _ := ctx.Value(interruptKey{}).(<-chan struct{})
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-interrupt:
		return context.Canceled
	}
}

type interruptKey struct{}

// WithInterrupt names a channel whose closing ends the wait of a call for
// its rate, with context.Canceled, and nothing else of the call: for a
// front end whose requests may be given up while they wait, and not while
// they change something.
func WithInterrupt(ctx context.Context, interrupt <-chan struct{}) context.Context {
	return context.WithValue(ctx, interruptKey{}, interrupt)
}

// forget drops what is left of the rates that the limits of a subject no
// longer have: a rate that is set again starts full.
func (p *pacer) forget(s Subject, l Limits) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for kind, rate := range map[rateKind]uint64{rateOps: l.OpsRate, rateRead: l.ReadRate, rateWrite: l.WriteRate} {
		if rate == 0 {
			delete(p.buckets, rateKey{s, kind})
		}
	}
}

type callerKey struct{}

// WithCaller says who the rates of a call count for, where its credentials
// are not those of who asks: a front end reads and writes an open file with
// the rights of whoever opened it.
func WithCaller(ctx context.Context, uid, gid uint32) context.Context {
	return context.WithValue(ctx, callerKey{}, [2]uint32{uid, gid})
}

// HasRates says whether a limit of how fast a subject may go is set.
func (l Limits) HasRates() bool {
	return l.ReadRate != 0 || l.WriteRate != 0 || l.OpsRate != 0
}

// paced says whether any rate can be limited: with the limits that were
// set, whether one of them has a rate; with another Limiter, always.
func (fs *FS) paced() bool {
	return fs.opts.Limiter != nil || fs.quota.stored.rated.Load() > 0
}

// notDrawn is the cost of an operation for a rate that it has nothing to
// do with. A cost of zero is of an operation that will draw afterwards: it
// waits for the debt that is there.
const notDrawn = -1

// pace is called where an operation of a caller begins, with the bytes it
// reads and writes, as far as it knows them: zero if it will say later
// (paid), notDrawn if it does neither. It waits until the caller may go on,
// and draws the operation and the bytes.
func (fs *FS) pace(ctx context.Context, cred Cred, read, write int) error {
	if !fs.paced() {
		return nil
	}
	wait, err := fs.draw(ctx, cred, 1, read, write)
	if err != nil || wait <= 0 {
		return err
	}
	p := &fs.pacer
	p.waits.Add(1)
	p.waited.Add(int64(wait))
	return p.sleep(ctx, wait)
}

// paid draws what an operation read and wrote that was not known when it
// began. It does not wait: those after it do.
func (fs *FS) paid(ctx context.Context, cred Cred, read, write int) {
	if !fs.paced() || read <= 0 && write <= 0 {
		return
	}
	// A Limiter that fails has failed the operations that began.
	_, _ = fs.draw(ctx, cred, notDrawn, read, write)
}

// draw takes the costs out of the buckets of the caller and returns how
// long the caller has to wait for the debts that were there.
func (fs *FS) draw(ctx context.Context, cred Cred, ops, read, write int) (time.Duration, error) {
	uid, gid := cred.UID, cred.GID
	if c, ok := ctx.Value(callerKey{}).([2]uint32); ok {
		uid, gid = c[0], c[1]
	}
	subjects := subjectsOf(uid, gid)
	var limits [len(subjects)]Limits
	any := false
	for i, s := range subjects {
		var err error
		if limits[i], err = fs.quota.limiter.Limits(ctx, s); err != nil {
			return 0, storeError(err)
		}
		any = any || limits[i].HasRates()
	}
	if !any {
		return 0, nil
	}
	p := &fs.pacer
	now := fs.opts.Now()
	var wait time.Duration
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range subjects {
		for _, r := range [...]struct {
			kind rateKind
			rate uint64
			cost int
		}{{rateOps, limits[i].OpsRate, ops}, {rateRead, limits[i].ReadRate, read}, {rateWrite, limits[i].WriteRate, write}} {
			if r.rate == 0 || r.cost < 0 {
				continue
			}
			key := rateKey{s, r.kind}
			b := p.buckets[key]
			if b == nil {
				b = &rateBucket{tokens: float64(r.rate), at: now}
				p.buckets[key] = b
			}
			wait = max(wait, b.draw(now, r.rate, float64(r.cost)))
		}
	}
	return wait, nil
}
