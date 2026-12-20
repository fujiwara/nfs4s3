package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

const (
	// DefaultFollowInterval is how often a follower looks for what the
	// writer has committed.
	DefaultFollowInterval = 5 * time.Second

	// catchUpInterval is how often a follower that takes over looks.
	catchUpInterval = 20 * time.Millisecond
)

// Follower keeps a local copy of the database of the writer, so that taking
// over needs no restore: it reads the head, restores from the directory the
// head points to, and applies what the writer adds there. It writes nothing
// to the object store.
//
// The files of a directory do not continue those of another. When the head
// points elsewhere, because the writer was replaced, the follower starts
// over with a restore.
//
// See Promote for how it becomes the writer.
type Follower struct {
	opts     Options
	interval time.Duration
	logger   *slog.Logger
	dbPath   string

	stop context.CancelFunc
	done chan struct{}

	// mu guards what describes the copy.
	mu sync.Mutex
	// generation is the directory that the copy is of, or zero.
	generation uint64
	// restored is whether the copy is complete up to some transaction.
	restored bool
	// failed is why following that directory ended.
	failed error
}

// FollowerStatus describes the copy of a follower.
type FollowerStatus struct {
	// Generation is the replica directory that the follower follows, or
	// zero when it has none.
	Generation uint64
	// Restored is whether the database was restored from it. Until then
	// taking over restores as a process without a copy does.
	Restored bool
	// TXID is the last transaction of the writer that was applied.
	TXID uint64
}

// Follow starts a follower. Options.Dir holds the copy, and is cleared.
// interval is how often it looks for changes; zero means
// DefaultFollowInterval.
func Follow(opts Options, interval time.Duration) (*Follower, error) {
	if opts.ObjectStore == nil {
		return nil, errors.New("sqlitestore: object store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if interval <= 0 {
		interval = DefaultFollowInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &Follower{
		opts:     opts,
		interval: interval,
		logger:   opts.Logger,
		dbPath:   filepath.Join(opts.Dir, dbFileName),
		stop:     cancel,
		done:     make(chan struct{}),
	}
	go f.run(ctx)
	return f, nil
}

// Status returns what the follower has.
func (f *Follower) Status() FollowerStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := FollowerStatus{Generation: f.generation, Restored: f.restored}
	if f.restored {
		if txid, err := litestream.ReadTXIDFile(f.dbPath); err == nil {
			st.TXID = uint64(txid)
		}
	}
	return st
}

// Close stops the follower. The copy stays where it is.
func (f *Follower) Close() {
	f.stop()
	<-f.done
}

// run follows the directory that the head points to until ctx ends.
func (f *Follower) run(ctx context.Context) {
	defer close(f.done)
	var (
		following uint64
		cancel    context.CancelFunc
		ended     chan struct{}
	)
	end := func() {
		if cancel != nil {
			cancel()
			<-ended
			cancel = nil
		}
	}
	defer end()
	ticker := time.NewTicker(f.interval)
	defer ticker.Stop()
	for {
		h, _, found, err := readHead(ctx, f.opts.ObjectStore, headKey(f.opts.Prefix))
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			f.logger.Warn("standby: failed to read the head", "error", err)
		case !found || h.Data == 0:
			// No writer has published a database yet.
		default:
			f.mu.Lock()
			failed := f.failed
			f.mu.Unlock()
			if h.Data == following && failed == nil {
				break
			}
			end()
			if failed != nil {
				f.logger.Warn("standby: following ended, starting over", "generation", following, "error", failed)
			}
			following = h.Data
			if err := clearDir(f.opts.Dir); err != nil {
				f.logger.Error("standby: failed to clear the local directory", "error", err)
				following = 0
				break
			}
			f.mu.Lock()
			f.generation, f.restored, f.failed = following, false, nil
			f.mu.Unlock()
			f.logger.Info("standby: restoring", "generation", following)
			fctx, c := context.WithCancel(ctx)
			cancel = c
			ended = make(chan struct{})
			go func(generation uint64, ended chan struct{}) {
				defer close(ended)
				start := time.Now()
				err := f.follow(fctx, generation, f.interval, func() error {
					f.mu.Lock()
					f.restored = true
					f.mu.Unlock()
					f.logger.Info("standby: restored, following", "generation", generation, "seconds", time.Since(start).Seconds())
					return nil
				}, nil)
				if err != nil && fctx.Err() == nil {
					f.mu.Lock()
					f.failed = err
					f.mu.Unlock()
				}
			}(following, ended)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// follow restores the database from a directory, unless the copy is there
// already, and applies what is added to the directory until ctx ends.
//
// final, if not nil, is what the directory holds, when it is sealed: the
// following then asks for no listing, of which it takes a dozen to begin.
func (f *Follower) follow(ctx context.Context, generation uint64, interval time.Duration, onRestored func() error, final *listing) error {
	src := litestream.NewDB(f.dbPath)
	src.Logger = f.logger
	client := newReplicaClient(f.opts.ObjectStore, generationRoot(f.opts.Prefix, generation), f.logger)
	client.spill = f.opts.Dir
	client.final = final
	// Zero when there is no copy yet.
	applied, err := litestream.ReadTXIDFile(f.dbPath)
	if err != nil {
		return err
	}
	client.startReadAhead(ctx, applied)
	src.Replica = litestream.NewReplicaWithClient(src, client)
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = f.dbPath
	opt.IntegrityCheck = litestream.IntegrityCheckQuick
	opt.Follow = true
	opt.FollowInterval = interval
	opt.OnRestored = onRestored
	return src.Replica.Restore(ctx, opt)
}

// take ends the following and reports whether the copy is a restored one of
// the given directory.
func (f *Follower) take(generation uint64) bool {
	f.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	return generation != 0 && f.generation == generation && f.restored && f.failed == nil
}

// catchUp applies what the copy has not got of its directory and makes it
// the database of a writer. The directory must be sealed: then nothing is added to it, and what is there is what a restore
// would read. See tla/Takeover.tla: looking before the seal loses what the
// writer acknowledged in between.
func (f *Follower) catchUp(ctx context.Context) error {
	root := generationRoot(f.opts.Prefix, f.generation)
	l, err := newReplicaClient(f.opts.ObjectStore, root, f.logger).list(ctx)
	if err != nil {
		return fmt.Errorf("list %s: %w", root, err)
	}
	if !l.sealed {
		return fmt.Errorf("%s is not sealed", root)
	}
	at := func() (ltx.TXID, error) { return litestream.ReadTXIDFile(f.dbPath) }
	txid, err := at()
	if err != nil {
		return err
	}
	if txid < l.last {
		// Follow until the copy is there. The end of the following is
		// asked for only between two files, so that none is half
		// applied.
		fctx, cancel := context.WithCancel(ctx)
		ended := make(chan error, 1)
		go func() { ended <- f.follow(fctx, f.generation, catchUpInterval, nil, l) }()
		ticker := time.NewTicker(catchUpInterval)
		for txid < l.last && err == nil {
			select {
			case err = <-ended:
				if err == nil {
					err = errors.New("following ended")
				}
				ended <- err
			case <-ticker.C:
				txid, err = at()
			}
		}
		ticker.Stop()
		cancel()
		if ferr := <-ended; err == nil && ferr != nil && !errors.Is(ferr, context.Canceled) {
			err = ferr
		}
		if err == nil {
			txid, err = at()
		}
		if err != nil {
			return fmt.Errorf("at transaction %s of %s: %w", txid, l.last, err)
		}
	}
	if txid != l.last {
		return fmt.Errorf("the copy is at transaction %s, and the last one that can be read is %s", txid, l.last)
	}
	return f.release()
}

// release makes the copy the database of a writer: what the following left
// beside it goes.
func (f *Follower) release() error {
	for _, name := range []string{litestream.TXIDPath(f.dbPath), f.dbPath + "-wal", f.dbPath + "-shm"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.RemoveAll(litestream.NewDB(f.dbPath).MetaPath())
}

// Promote makes the follower the writer of the store, as Open does for a
// process without a copy, with what is left to apply in place of the
// restore:
//
//  1. Replace the head, as Open does.
//  2. If the head does not point to the directory that was followed, or the
//     copy is not complete, restore as Open does.
//  3. Seal that directory, and only then apply what the copy has not got.
//  4. Go on as Open does.
//
// The follower is closed, whatever the result.
func (f *Follower) Promote(ctx context.Context) (*Store, error) {
	return open(ctx, f.opts, f)
}

func clearDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("sqlitestore: clear %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sqlitestore: create %s: %w", dir, err)
	}
	return nil
}
