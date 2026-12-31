// Package sqlitestore implements metastore.Store on SQLite replicated to the
// object store by Litestream, which is embedded as a library.
package sqlitestore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
	_ "modernc.org/sqlite" // the driver Litestream itself uses

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
)

const (
	dbFileName = "meta.db"

	// maxGroupSize bounds the batches that share one sync.
	maxGroupSize = 1024

	// maxPipeline bounds Options.Pipeline.
	maxPipeline = 64

	// DefaultFenceCheckInterval is how often an idle store checks that it
	// is still the writer.
	DefaultFenceCheckInterval = 10 * time.Second
)

// Options configure Open.
type Options struct {
	// ObjectStore holds the replica.
	ObjectStore objstore.Store

	// Prefix is the key prefix of the replica, without a trailing slash.
	Prefix string

	// Dir is a local directory for the SQLite file. Open removes whatever
	// it contains and restores the database from the object store.
	Dir string

	// FenceCheckInterval is how often the store checks in the background
	// that it is still the writer, so that a fenced writer notices even
	// when it commits nothing. Zero means DefaultFenceCheckInterval, and a
	// negative value disables the check.
	FenceCheckInterval time.Duration

	// Note makes the store leave a note in the object store that says
	// where its process runs, for the processes that open with Guard,
	// and take it back when it is closed.
	Note bool

	// Node names where this process runs, in its note and for Guard.
	// A note of the same node is of a process that this one can see.
	// Empty means the name of the host.
	Node string

	// Guard makes Open fail with an InUseError when the writer of the
	// store has left its note and is not known to have ended, instead
	// of taking the store away from it. A follower that is promoted does
	// not look.
	Guard bool

	// GroupCommitWindow is how long the store waits for more batches
	// after the first one of a group has arrived. All batches of a group
	// share one upload. Zero does not wait: a group is then what arrived
	// during the upload of the previous one.
	GroupCommitWindow time.Duration

	// RetryInterval is how long a commit waits before it tries again to
	// reach the object store. The wait doubles with every failure, up to
	// five seconds. Default 100 ms.
	RetryInterval time.Duration

	// Pipeline is how many commits may be on their way to the object
	// store at a time. With one, a commit is uploaded after the one
	// before it has arrived; with more, their uploads overlap, and a
	// commit is acknowledged when it and all before it have arrived.
	// Default 1.
	Pipeline int

	// LazyInterval is how long a batch given to CommitLazy may wait for
	// its upload. Zero makes CommitLazy the same as Commit.
	LazyInterval time.Duration

	// Compaction tunes how Litestream merges and expires the files of the
	// replica. The zero value uses the defaults.
	Compaction Compaction

	// noCompactionMonitors keeps Litestream from compacting and the store
	// from writing snapshots and removing what they replace on the
	// clock. For tests that do these steps in an order of their own.
	noCompactionMonitors bool

	// snapshotTick replaces the timer of the periodic snapshot: it gets
	// how long the store would wait, and the store goes on when the
	// channel has a value. For tests.
	snapshotTick func(wait time.Duration) <-chan time.Time

	// OnCommit, if set, is called after every group of batches has
	// reached the object store, with the number of batches and the time
	// from the first of them being taken up until then.
	OnCommit func(batches int, d time.Duration)

	// OnFenced, if set, is called once, on a goroutine of its own, when
	// the store finds that another writer has taken over. From then on
	// every operation fails with ErrFenced.
	OnFenced func()

	// Logger receives the logs of the store and of Litestream. Nil
	// discards them.
	Logger *slog.Logger
}

// Compaction is the schedule on which Litestream maintains the replica.
// Zero fields take the defaults of DefaultCompaction.
type Compaction struct {
	// Intervals are the compaction intervals of level 1 and up. Each
	// level merges the files of the level below.
	Intervals []time.Duration

	// L0Retention is how long level 0 files are kept after they have been
	// merged into level 1.
	L0Retention time.Duration

	// L0RetentionCheckInterval is how often expired level 0 files are
	// looked for.
	L0RetentionCheckInterval time.Duration

	// SnapshotInterval is how often a full snapshot is written. A writer
	// writes its first at a time of its own choice within the interval,
	// and not in the first twenty-fourth of it.
	SnapshotInterval time.Duration

	// SnapshotRetention is how long snapshots and the files they
	// supersede are kept.
	SnapshotRetention time.Duration
}

// DefaultCompaction returns the schedule used when Options.Compaction is
// zero. Nobody reads the replica while the writer runs, so level 0 files are
// kept only briefly; the fewer files there are, the faster the next start.
func DefaultCompaction() Compaction {
	return Compaction{
		Intervals:                []time.Duration{30 * time.Second, 5 * time.Minute, time.Hour},
		L0Retention:              time.Minute,
		L0RetentionCheckInterval: 15 * time.Second,
		SnapshotInterval:         24 * time.Hour,
		SnapshotRetention:        24 * time.Hour,
	}
}

func (c Compaction) withDefaults() Compaction {
	d := DefaultCompaction()
	if len(c.Intervals) == 0 {
		c.Intervals = d.Intervals
	}
	if c.L0Retention == 0 {
		c.L0Retention = d.L0Retention
	}
	if c.L0RetentionCheckInterval == 0 {
		c.L0RetentionCheckInterval = d.L0RetentionCheckInterval
	}
	if c.SnapshotInterval == 0 {
		c.SnapshotInterval = d.SnapshotInterval
	}
	if c.SnapshotRetention == 0 {
		c.SnapshotRetention = d.SnapshotRetention
	}
	return c
}

// Store is a metastore.Store backed by SQLite and Litestream.
type Store struct {
	// continues is the last transaction of the directory that the
	// directory of this writer continues, or zero.
	continues ltx.TXID
	logger    *slog.Logger
	// snapshotTick is Options.snapshotTick.
	snapshotTick func(wait time.Duration) <-chan time.Time
	objectStore  objstore.Store
	headKey      string
	// ownerKey is where the note of this writer is, if it left one.
	ownerKey string
	writer   string
	headETag string // of the head this writer published
	// headMu is held while the head is written or looked at.
	headMu sync.Mutex
	// lsOpen is whether Litestream was opened, and is to be closed.
	lsOpen bool
	root   string // replica directory of this writer generation

	lsdb    *litestream.DB
	lsstore *litestream.Store
	wdb     *sql.DB // the single write connection
	rdb     *sql.DB // read connections
	rq      *prepared

	// mu is held shared by every operation and exclusively by Close, so
	// that Close waits for the commits in progress.
	mu     sync.RWMutex
	closed bool

	fenced   atomic.Bool
	onFenced func()

	requests chan *commitRequest
	// settling are the groups that are committed locally and wait for the
	// object store, in the order of their commits.
	settling chan *group
	done     chan struct{}
	window   time.Duration
	retry    time.Duration
	lazy     time.Duration

	onCommit func(batches int, d time.Duration)
	// What Stats reports.
	commits, batches, syncRetries atomic.Uint64
	// pending are the groups that wait for the object store, in the
	// order in which they were taken up. Stats reports the first. Two
	// loops add and remove them, and one variable that both set did not
	// hold what models/pending.qnt asks for.
	pendingMu sync.Mutex
	pending   []*group

	// closing is closed when Close begins. It ends the wait of commits
	// that cannot reach the object store.
	closing   chan struct{}
	closeOnce sync.Once

	// background stops the fence check and the cleanup of old generations.
	background context.CancelFunc
	wg         sync.WaitGroup
}

// commitRequest is a batch to commit. One without a batch only waits for
// what was committed before it.
type commitRequest struct {
	batch *metastore.Batch
	// lazy requests are answered when the batch is committed locally.
	lazy bool
	err  chan error
}

// group is the requests that share one sync.
type group struct {
	// requests are the ones that wait for the object store.
	requests []*commitRequest
	// batches counts the batches that the sync of the group persists.
	batches int
	// start is when the group began to wait for the object store.
	start   time.Time
	uploads uploads
	// idle groups found nothing to sync: they wait for the groups
	// before them only.
	idle bool
}

var (
	_ metastore.Lazy   = (*Store)(nil)
	_ metastore.Viewer = (*Store)(nil)
)

// Open becomes the only writer of the store and restores the database from
// the object store.
//
// It works in this order, which is what makes a commit that the previous
// writer acknowledged impossible to lose:
//
//  1. Replace the head object with a conditional write. The previous writer
//     checks the head after every sync and no longer acknowledges anything.
//  2. Restore the database from the replica directory the head points to.
//  3. Replicate it into a new directory that belongs to this writer alone.
//  4. Point the head at the new directory, again with a conditional write.
//     This fails with ErrFenced if yet another writer has claimed the store.
func Open(ctx context.Context, opts Options) (*Store, error) {
	return open(ctx, opts, nil)
}

// open is Open, or Follower.Promote when a follower is given.
func open(ctx context.Context, opts Options, follower *Follower) (_ *Store, err error) {
	if follower != nil {
		// Whatever comes of it, the copy is no longer followed.
		defer follower.Close()
	}
	if opts.ObjectStore == nil {
		return nil, errors.New("sqlitestore: object store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.FenceCheckInterval == 0 {
		opts.FenceCheckInterval = DefaultFenceCheckInterval
	}
	compaction := opts.Compaction.withDefaults()

	s := &Store{
		logger:       opts.Logger,
		snapshotTick: opts.snapshotTick,
		objectStore:  opts.ObjectStore,
		onFenced:     opts.OnFenced,
		headKey:      headKey(opts.Prefix),
		requests:     make(chan *commitRequest, maxGroupSize),
		settling:     make(chan *group, maxPipeline),
		done:         make(chan struct{}),
		closing:      make(chan struct{}),
		window:       opts.GroupCommitWindow,
		retry:        opts.RetryInterval,
		lazy:         opts.LazyInterval,
		onCommit:     opts.OnCommit,
	}
	if s.retry <= 0 {
		s.retry = defaultRetryInterval
	}
	if opts.Guard && follower == nil {
		if err := inUse(ctx, s.objectStore, opts.Prefix, opts.Node); err != nil {
			return nil, err
		}
	}
	h, etag, err := claimHead(ctx, s.objectStore, s.headKey)
	if err != nil {
		return nil, err
	}
	if opts.Note {
		// From the claim on: restoring can take long, and the head
		// names this process already.
		s.ownerKey = ownerKey(opts.Prefix, h.Generation)
		s.writer = h.Writer
		writers.Store(s.writer, struct{}{})
		if err := writeOwner(ctx, s.objectStore, s.ownerKey, thisOwner(h.Writer, opts.Node)); err != nil {
			writers.Delete(s.writer)
			return nil, fmt.Errorf("sqlitestore: leave the note of the writer: %w", err)
		}
		defer func() {
			if err != nil {
				s.removeOwner(context.WithoutCancel(ctx))
			}
		}()
	}
	s.root = generationRoot(opts.Prefix, h.Generation)
	opts.Logger.Info("claimed the metadata store", "generation", h.Generation, "data", h.Data, "chain", len(h.Chain))
	published := false
	defer func() {
		if err == nil || published || errors.Is(err, metastore.ErrFenced) {
			return
		}
		// A process that claimed the store after this one removes the
		// directories that this one reads, and its own, once it is the
		// writer and its directory is complete. Then the head is no
		// longer ours, and that is what happened.
		if info, herr := s.objectStore.Head(context.WithoutCancel(ctx), s.headKey); herr == nil && info.ETag != etag {
			err = fmt.Errorf("%w: the head was replaced (%w)", metastore.ErrFenced, err)
		}
	}()

	// The local files are only a cache of the replica. Starting from the
	// replica every time keeps a stale local copy from being trusted. A
	// follower has a copy that it applied the replica to itself; it is of
	// use only if it is of the directory that the head points to.
	warm := follower != nil && follower.take(h)
	if !warm {
		if err := clearDir(opts.Dir); err != nil {
			return nil, err
		}
	}
	dbPath := filepath.Join(opts.Dir, dbFileName)
	// What the store holds: the directory that the head points to, with
	// those that it continues, and what was listed there after the seal.
	var (
		from  *replicaClient
		held  *listing
		chain []link
	)
	if h.Data != 0 {
		// From here on the writer of that directory, if it still runs,
		// adds nothing to it.
		from = headClient(s.objectStore, opts.Prefix, h, opts.Logger)
		from.spill = opts.Dir
		err := seal(ctx, from)
		if err == nil {
			if held, err = from.list(ctx); err == nil && !held.sealed {
				err = fmt.Errorf("sqlitestore: %s is not sealed", from.root)
			}
		}
		if err == nil {
			// Nothing but what was listed is read: a file that
			// the writer of the directory adds after it is beyond
			// what this writer goes on from.
			from.final = held
			chain = nextChain(h, held)
		}
		if err == nil && held.last <= 1 {
			// Litestream takes the first transaction for a snapshot
			// of its own kind and does not go on from it. The
			// database is as good as empty: copy it, as a
			// directory that continues none does.
			chain = nil
		}
		if err == nil && warm {
			start := time.Now()
			cerr := follower.catchUp(ctx, from, held)
			switch {
			case cerr == nil:
				opts.Logger.Info("caught up with the metadata", "seconds", time.Since(start).Seconds())
			case ctx.Err() != nil:
				err = cerr
			default:
				// The copy cannot be trusted: restore.
				opts.Logger.Warn("failed to catch up with the metadata, restoring", "error", cerr)
				warm = false
				err = clearDir(opts.Dir)
			}
		}
		if err == nil && !warm {
			start := time.Now()
			for attempt := 1; ; attempt++ {
				err = restore(ctx, opts.Logger, from, dbPath)
				if !errors.Is(err, os.ErrNotExist) || attempt == restoreAttempts {
					break
				}
				// The writer of the directory, as long as it does
				// not know that it was replaced, compacts what it
				// wrote and removes the level 0 files that it has
				// compacted. The directory holds the same
				// transactions in other files then: list them.
				opts.Logger.Warn("a file of the sealed directory is gone, listing it again", "error", err)
				from.final = nil
				again, lerr := from.list(ctx)
				if lerr != nil {
					err = lerr
					break
				}
				if !again.sealed || again.last != held.last {
					err = fmt.Errorf("sqlitestore: %s was sealed after %d and now ends at %d", from.root, held.last, again.last)
					break
				}
				held, from.final = again, again
				if chain != nil {
					chain = nextChain(h, held)
				}
			}
			if err == nil {
				// The time of a start grows with this.
				var size int64
				if info, serr := os.Stat(dbPath); serr == nil {
					size = info.Size()
				}
				opts.Logger.Info("restored the metadata", "bytes", size, "seconds", time.Since(start).Seconds())
			}
		}
		if err != nil {
			return nil, err
		}
	}

	defer func() {
		if err != nil {
			s.closeDBs()
		}
	}()
	if s.wdb, err = openSQL(dbPath, false, replicated); err != nil {
		return nil, err
	}
	s.wdb.SetMaxOpenConns(1)
	if _, err := s.wdb.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("sqlitestore: create schema: %w", err)
	}
	if _, err := s.wdb.ExecContext(ctx, setGeneration, h.Generation); err != nil {
		return nil, fmt.Errorf("sqlitestore: record writer generation: %w", err)
	}
	if chain != nil {
		// Litestream would see the file as a new database and begin
		// the new directory with a snapshot of all of it. Told where
		// the file is, it goes on from there: the new directory
		// continues the others.
		if err := writeAnchor(ctx, dbPath, from, held); err != nil {
			return nil, fmt.Errorf("sqlitestore: continue %s: %w", from.root, err)
		}
	}
	s.lsdb = litestream.NewDB(dbPath)
	// Only the commit loop syncs, so that it knows when a commit has
	// reached the object store.
	s.lsdb.MonitorInterval = 0
	client := newReplicaClient(s.objectStore, s.root, opts.Logger)
	client.spill = opts.Dir
	if chain != nil {
		// Litestream sees the directory of this writer alone. It
		// compacts and removes there, and the directories of the
		// chain go when the chain is cut: what it had listed of them
		// would be gone in the middle of a compaction, and what it
		// knew of their levels would not match what is left.
		s.continues = held.last
		client.after = held.last
	}
	replica := litestream.NewReplicaWithClient(s.lsdb, client)
	replica.MonitorEnabled = false
	s.lsdb.Replica = replica

	levels := litestream.CompactionLevels{{Level: 0}}
	for i, interval := range compaction.Intervals {
		levels = append(levels, &litestream.CompactionLevel{Level: i + 1, Interval: interval})
	}
	s.lsstore = litestream.NewStore([]*litestream.DB{s.lsdb}, levels)
	s.lsstore.Logger = quiet(opts.Logger)
	s.lsstore.CompactionMonitorEnabled = !opts.noCompactionMonitors
	s.lsstore.L0Retention = compaction.L0Retention
	s.lsstore.L0RetentionCheckInterval = compaction.L0RetentionCheckInterval
	s.lsstore.SnapshotInterval = noSnapshotOnTheClock
	s.lsstore.SnapshotRetention = compaction.SnapshotRetention
	s.lsdb.SetLogger(quiet(opts.Logger))
	s.lsdb.L0Retention = compaction.L0Retention
	if err := s.lsstore.Open(ctx); err != nil {
		return nil, fmt.Errorf("sqlitestore: open litestream: %w", err)
	}
	s.lsOpen = true

	if s.rdb, err = openSQL(dbPath, true, replicated); err != nil {
		return nil, err
	}
	s.rq = &prepared{db: s.rdb}
	if err := s.replicateAtOpen(ctx); err != nil {
		return nil, err
	}
	if h, s.headETag, err = publishHead(ctx, s.objectStore, s.headKey, h, chain, etag); err != nil {
		return nil, err
	}
	published = true

	bg, cancel := context.WithCancel(context.Background())
	s.background = cancel
	s.wg.Go(func() {
		// The directories of the chain hold what this one does not,
		// until it has a snapshot and the head no longer names them.
		// See models/takeover.qnt: removed before, what they hold is
		// lost.
		if err := s.cutChain(bg, h); err != nil {
			if bg.Err() == nil && !errors.Is(err, metastore.ErrFenced) {
				s.logger.Error("failed to cut the chain of replica generations", "error", err)
			}
			return
		}
		// The directories of earlier generations are garbage now. A
		// failure only leaves them for the next writer to remove.
		files, size, err := removeOtherGenerations(bg, s.objectStore, opts.Prefix, h.Generation)
		if err != nil && bg.Err() == nil {
			s.logger.Warn("failed to remove old replica generations", "error", err)
		}
		if files > 0 {
			s.logger.Info("removed the replicas of earlier generations", "files", files, "bytes", size)
		}
		if err := removeOtherOwners(bg, s.objectStore, opts.Prefix, h.Generation); err != nil && bg.Err() == nil {
			s.logger.Warn("failed to remove the notes of earlier writers", "error", err)
		}
	})
	if !opts.noCompactionMonitors {
		s.wg.Go(func() { s.snapshotLoop(bg, compaction.SnapshotInterval) })
	}
	if opts.FenceCheckInterval > 0 {
		s.wg.Go(func() { s.watchHead(bg, opts.FenceCheckInterval) })
	}
	if opts.Pipeline > 1 {
		client.startPipeline(min(opts.Pipeline, maxPipeline), s.retry, s.closing)
	}
	go s.commitLoop()
	go s.settleLoop()
	return s, nil
}

// restoreAttempts bounds how often a restore lists the sealed directory
// again after a file of it was removed.
const restoreAttempts = 5

// nextChain is the chain of a directory that continues the one a head points
// to, of which held is the listing after its seal.
func nextChain(h head, held *listing) []link {
	last := link{Generation: h.Data, Last: uint64(held.last)}
	if held.snapshot {
		// Its writer had a snapshot and did not come to cut the
		// chain: the directory holds everything.
		return []link{last}
	}
	return append(slices.Clone(h.Chain), last)
}

// cutChain sees to it that the directory of this writer has a snapshot of
// the database and then takes the chain out of the head. It returns when the head
// names no other directory.
func (s *Store) cutChain(ctx context.Context, h head) error {
	if len(h.Chain) == 0 {
		return nil
	}
	start := time.Now()
	wait := s.retry
	pause := func(what string, err error) error {
		s.logger.Warn(what+", retrying", "error", err, "wait", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
		return nil
	}
	// Litestream writes a snapshot by itself when a directory has none,
	// and one at a time is enough: each holds an index of all pages. So
	// the snapshot is asked for the way Litestream asks, which waits its
	// turn and finds one that is there.
	var size int64
	for {
		info, err := s.lsstore.CompactDB(ctx, s.lsdb, s.lsstore.SnapshotLevel())
		if errors.Is(err, litestream.ErrCompactionTooEarly) || errors.Is(err, litestream.ErrNoCompaction) {
			var have ltx.FileInfo
			if have, err = s.lsdb.MaxLTXFileInfo(ctx, litestream.SnapshotLevel); err == nil && have.MaxTXID < s.continues {
				err = fmt.Errorf("the snapshot of the directory ends at %s, before %s", have.MaxTXID, s.continues)
			}
			info = &have
		}
		if err == nil {
			size = info.Size
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.fenced.Load() {
			return metastore.ErrFenced
		}
		if errors.Is(err, litestream.ErrMaintenanceBusy) || errors.Is(err, litestream.ErrDBNotReady) {
			// A compaction or the snapshot of Litestream is under way.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.retry):
			}
			continue
		}
		if err := pause("failed to write a snapshot of the metadata", err); err != nil {
			return err
		}
	}
	// A look at the head must not come between the write and its result.
	s.headMu.Lock()
	defer s.headMu.Unlock()
	cut := h
	cut.Chain = nil
	for {
		etag, err := putHead(ctx, s.objectStore, s.headKey, cut, objstore.PutOptions{IfMatch: s.headETag})
		if err == nil {
			s.headETag = etag
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, objstore.ErrPreconditionFailed) {
			s.markFenced()
			return fmt.Errorf("%w: %w", metastore.ErrFenced, err)
		}
		if err := pause("failed to cut the chain of replica generations", err); err != nil {
			return err
		}
	}
	s.logger.Info("the replica is complete in its own directory", "generation", h.Generation,
		"snapshot_bytes", size, "seconds", time.Since(start).Seconds())
	return nil
}

// writeAnchor tells Litestream that the database at dbPath is at the last
// transaction of held, and that nothing of its write-ahead log is
// replicated yet. Litestream then replicates what is written from here on,
// and no snapshot of the file.
//
// Litestream keeps the level 0 files it wrote beside the database, and goes
// on from the last when that says where in the log it ends. Such a file is
// written here. It has the pages of the transaction, if that is a file of
// its own in the object store. No compaction reads them: Litestream lists
// the directory of this writer, which begins with the next transaction.
func writeAnchor(ctx context.Context, dbPath string, from *replicaClient, held *listing) error {
	var wal [32]byte
	f, err := os.Open(dbPath + "-wal")
	if err != nil {
		return err
	}
	_, err = io.ReadFull(f, wal[:])
	f.Close()
	if err != nil {
		return fmt.Errorf("read the header of the write-ahead log: %w", err)
	}
	hdr := ltx.Header{
		Version:   ltx.Version,
		Flags:     ltx.HeaderFlagNoChecksum,
		MinTXID:   held.last,
		MaxTXID:   held.last,
		Timestamp: time.Now().UnixMilli(),
	}
	type page struct {
		hdr  ltx.PageHeader
		data []byte
	}
	var pages []page
	own := false
	for _, info := range held.files {
		own = own || info.Level == 0 && info.MinTXID == held.last && info.MaxTXID == held.last
	}
	if own {
		rc, err := from.OpenLTXFile(ctx, 0, held.last, held.last, 0, 0)
		if err != nil {
			return err
		}
		defer rc.Close()
		dec := ltx.NewDecoder(rc)
		if err := dec.DecodeHeader(); err != nil {
			return fmt.Errorf("read transaction %s: %w", held.last, err)
		}
		hdr = dec.Header()
		for {
			p := page{data: make([]byte, hdr.PageSize)}
			if err := dec.DecodePage(&p.hdr, p.data); err == io.EOF {
				break
			} else if err != nil {
				return fmt.Errorf("read transaction %s: %w", held.last, err)
			}
			pages = append(pages, p)
		}
		if err := dec.Close(); err != nil {
			return fmt.Errorf("read transaction %s: %w", held.last, err)
		}
	} else {
		db, err := os.Open(dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		var head [100]byte
		if _, err := io.ReadFull(db, head[:]); err != nil {
			return fmt.Errorf("read the header of the database: %w", err)
		}
		hdr.PageSize = uint32(binary.BigEndian.Uint16(head[16:18]))
		if hdr.PageSize == 1 {
			hdr.PageSize = 65536
		}
		info, err := db.Stat()
		if err != nil {
			return err
		}
		hdr.Commit = uint32(info.Size() / int64(hdr.PageSize))
		p := page{hdr: ltx.PageHeader{Pgno: 1}, data: make([]byte, hdr.PageSize)}
		if _, err := db.ReadAt(p.data, 0); err != nil {
			return fmt.Errorf("read the first page of the database: %w", err)
		}
		pages = append(pages, p)
	}
	// The log from its header on is what is to be replicated.
	hdr.WALOffset, hdr.WALSize = 32, 0
	hdr.WALSalt1 = binary.BigEndian.Uint32(wal[16:20])
	hdr.WALSalt2 = binary.BigEndian.Uint32(wal[20:24])

	name := litestream.NewDB(dbPath).LTXPath(0, held.last, held.last)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	out, err := os.Create(name)
	if err != nil {
		return err
	}
	defer out.Close()
	enc, err := ltx.NewEncoder(out)
	if err != nil {
		return err
	}
	if err := enc.EncodeHeader(hdr); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	for _, p := range pages {
		if err := enc.EncodePage(p.hdr, p.data); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return out.Close()
}

// restore downloads the database from a replica: a directory with those
// that it continues.
func restore(ctx context.Context, logger *slog.Logger, client *replicaClient, dbPath string) error {
	root := client.root
	src := litestream.NewDB(dbPath)
	src.Logger = quiet(logger)
	client.spill = filepath.Dir(dbPath)
	src.Replica = litestream.NewReplicaWithClient(src, client)
	if err := src.EnsureExists(ctx); err != nil {
		return fmt.Errorf("sqlitestore: restore from %s: %w", root, err)
	}
	// EnsureExists treats an empty replica as a new database. The head
	// says there is one, so its absence means lost data.
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("sqlitestore: restore from %s: the replica holds no database: %w", root, err)
	}
	// Drop what the restore left behind: what Litestream is to know of
	// the file is written anew.
	if err := os.RemoveAll(src.MetaPath()); err != nil {
		return fmt.Errorf("sqlitestore: clear %s: %w", src.MetaPath(), err)
	}
	return nil
}

const schema = `
CREATE TABLE IF NOT EXISTS kv (key BLOB PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS writer (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL);
`

const setGeneration = `
INSERT INTO writer (id, generation) VALUES (1, ?1)
ON CONFLICT (id) DO UPDATE SET generation = ?1
`

// replicated is how the file of a store with a replica is written: the local
// files are a cache of the replica, which every start throws away, and
// nothing reads them after a crash. So a commit need not reach the disk,
// only Litestream, which reads the files.
const replicated = "off"

func openSQL(dbPath string, readOnly bool, synchronous string) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(wal)")
	q.Add("_pragma", "synchronous("+synchronous+")")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: open %s: %w", dbPath, err)
	}
	if readOnly {
		// database/sql keeps two idle connections by default and closes
		// the others: with more readers at a time than that, every read
		// opens a connection.
		db.SetMaxIdleConns(64)
	}
	return db, nil
}

// replicate ships the local commits to the object store.
func (s *Store) replicate(ctx context.Context) error {
	err := s.lsdb.SyncAndWait(ctx)
	if errors.Is(err, objstore.ErrPreconditionFailed) {
		// Something else wrote into the directory of this generation.
		s.markFenced()
		return fmt.Errorf("%w: %w", metastore.ErrFenced, err)
	}
	if err != nil {
		return fmt.Errorf("sqlitestore: sync: %w", err)
	}
	return nil
}

// openSyncAttempts bounds how often the first sync of a start is tried.
const openSyncAttempts = 5

// replicateAtOpen is the first sync of a writer, into its own directory. As
// the other writes of a start, it does not make the start fail because the
// object store failed once: a file of the replica is created under a
// condition, which the client of the object store does not send again when
// its outcome is unknown. Trying again finds a file that did arrive, as a
// commit does. Unlike a commit, a start gives up after a few attempts: it
// has promised nothing yet.
func (s *Store) replicateAtOpen(ctx context.Context) error {
	wait := s.retry
	var err error
	for attempt := range openSyncAttempts {
		if attempt > 0 {
			s.logger.Warn("failed to sync at the start, retrying", "error", err, "wait", wait)
			select {
			case <-ctx.Done():
				return err
			case <-time.After(wait):
			}
			wait = min(2*wait, maxRetryInterval)
		}
		if s.continues != 0 {
			// Litestream works out from the files of a replica
			// where it goes on. This directory has none yet, and
			// a failed attempt makes Litestream forget.
			s.lsdb.Replica.SetPos(ltx.Pos{TXID: s.continues})
		}
		if err = s.replicate(ctx); err == nil || errors.Is(err, metastore.ErrFenced) {
			return err
		}
	}
	return err
}

// sync replicates the local commits. It returns before the level 0 files
// that it created are in the object store, when the store has a pipeline;
// what it wrote, and what is still on its way, is in u.
func (s *Store) sync(ctx context.Context, u *uploads) error {
	return s.replicate(withUploads(ctx, u))
}

// settle waits until what a sync wrote is known to be seen by a writer that
// takes over.
//
// A process that takes over seals the directory before it restores, so a
// level 0 file that was created was created before that. If all that was
// uploaded are such files, they only have to arrive.
//
// Otherwise (a snapshot stood in for the files, or nothing was uploaded
// because an earlier attempt had done it) the head tells: a writer that takes
// over replaces the head before it restores, so if the head is still ours
// after the upload, the upload was complete before the new writer started to
// read the replica. The look has to come after the upload for that.
func (s *Store) settle(u *uploads) error {
	for _, up := range u.pending {
		<-up.done
		if errors.Is(up.err, objstore.ErrPreconditionFailed) {
			// Something else is in the place of the file: a seal.
			s.markFenced()
			return fmt.Errorf("%w: %w", metastore.ErrFenced, up.err)
		}
		if up.err != nil {
			return up.err
		}
	}
	if u.created > 0 && u.other == 0 {
		return nil
	}
	wait := s.retry
	for {
		err := s.checkHead(context.Background())
		if err == nil || errors.Is(err, metastore.ErrFenced) {
			return err
		}
		s.syncRetries.Add(1)
		s.logger.Warn("failed to look at the head, retrying", "error", err, "wait", wait)
		select {
		case <-s.closing:
			return fmt.Errorf("%w before the commit was persisted: %w", metastore.ErrClosed, err)
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
}

// markFenced records that another writer has taken over, and tells the
// owner of the store the first time.
func (s *Store) markFenced() {
	if s.fenced.CompareAndSwap(false, true) && s.onFenced != nil {
		// The owner may close the store in response, which waits for
		// the goroutine this runs on.
		go s.onFenced()
	}
}

// checkHead reports ErrFenced when another writer has replaced the head.
func (s *Store) checkHead(ctx context.Context) error {
	s.headMu.Lock()
	defer s.headMu.Unlock()
	info, err := s.objectStore.Head(ctx, s.headKey)
	if err != nil {
		return fmt.Errorf("sqlitestore: check head: %w", err)
	}
	if info.ETag != s.headETag {
		s.markFenced()
		return fmt.Errorf("%w: the head was replaced", metastore.ErrFenced)
	}
	return nil
}

// watchHead lets a writer that commits nothing notice that it was fenced.
func (s *Store) watchHead(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.checkHead(ctx); errors.Is(err, metastore.ErrFenced) {
			s.logger.Error("fenced by another writer")
			return
		}
	}
}

// begin takes the shared lock for one operation.
func (s *Store) begin(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	switch {
	case s.closed:
		s.mu.RUnlock()
		return metastore.ErrClosed
	case s.fenced.Load():
		s.mu.RUnlock()
		return metastore.ErrFenced
	}
	return nil
}

func (s *Store) Get(ctx context.Context, key []byte) ([]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return get(context.WithoutCancel(ctx), s.rq, key)
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type rowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// prepared runs the queries of a database as prepared statements, each
// prepared once: a read is a query or two, and parsing them took more time
// than running them.
type prepared struct {
	db    *sql.DB
	stmts sync.Map // query -> *sql.Stmt
}

func (p *prepared) stmt(ctx context.Context, query string) (*sql.Stmt, error) {
	if st, ok := p.stmts.Load(query); ok {
		return st.(*sql.Stmt), nil
	}
	st, err := p.db.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	if old, loaded := p.stmts.LoadOrStore(query, st); loaded {
		st.Close()
		return old.(*sql.Stmt), nil
	}
	return st, nil
}

func (p *prepared) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	st, err := p.stmt(ctx, query)
	if err != nil {
		return p.db.QueryRowContext(ctx, query, args...)
	}
	return st.QueryRowContext(ctx, args...)
}

func (p *prepared) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st, err := p.stmt(ctx, query)
	if err != nil {
		return nil, err
	}
	return st.QueryContext(ctx, args...)
}

func get(ctx context.Context, q queryer, key []byte) ([]byte, error) {
	var value []byte
	err := q.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: get: %w", err)
	}
	if value == nil {
		value = []byte{}
	}
	return value, nil
}

func (s *Store) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return multiGet(ctx, s.rdb, keys)
}

func multiGet(ctx context.Context, db *sql.DB, keys [][]byte) ([][]byte, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	// One read transaction gives all keys the same view.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: begin read: %w", err)
	}
	defer tx.Rollback()
	values := make([][]byte, len(keys))
	for i, key := range keys {
		if values[i], err = get(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (s *Store) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("sqlitestore: scan limit must be positive: %d", limit)
	}
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return scan(context.WithoutCancel(ctx), s.rq, prefix, start, limit)
}

func scan(ctx context.Context, db rowsQueryer, prefix, start []byte, limit int) ([]metastore.KV, error) {
	lo := prefix
	if bytes.Compare(start, prefix) > 0 {
		lo = start
	}
	// BLOB keys compare bytewise (memcmp), which is the order the
	// interface promises.
	query := `SELECT key, value FROM kv WHERE 1`
	var args []any
	if len(lo) > 0 {
		query += ` AND key >= ?`
		args = append(args, lo)
	}
	if hi := metastore.PrefixEnd(prefix); hi != nil {
		query += ` AND key < ?`
		args = append(args, hi)
	}
	query += ` ORDER BY key LIMIT ?`
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: scan: %w", err)
	}
	defer rows.Close()
	var kvs []metastore.KV
	for rows.Next() {
		var kv metastore.KV
		if err := rows.Scan(&kv.Key, &kv.Value); err != nil {
			return nil, fmt.Errorf("sqlitestore: scan: %w", err)
		}
		if kv.Value == nil {
			kv.Value = []byte{}
		}
		kvs = append(kvs, kv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlitestore: scan: %w", err)
	}
	return kvs, nil
}

// View returns the store as it is now: a read transaction, which SQLite
// keeps at the state of its first read while the writer goes on.
func (s *Store) View(ctx context.Context) (metastore.View, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	tx, err := s.rdb.BeginTx(context.WithoutCancel(ctx), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: begin view: %w", err)
	}
	// The transaction has its state from its first read on, not from
	// its beginning.
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM kv LIMIT 1)`).Scan(&n); err != nil {
		tx.Rollback()
		return nil, fmt.Errorf("sqlitestore: begin view: %w", err)
	}
	return &view{tx: tx}, nil
}

type view struct{ tx *sql.Tx }

func (v *view) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("sqlitestore: scan limit must be positive: %d", limit)
	}
	return scan(ctx, v.tx, prefix, start, limit)
}

func (v *view) Close() error { return v.tx.Rollback() }

// Commit hands the batch to the commit loop and waits for its sync.
func (s *Store) Commit(ctx context.Context, batch *metastore.Batch) error {
	if batch.Len() == 0 {
		return s.request(ctx, nil)
	}
	return s.request(ctx, &commitRequest{batch: batch})
}

// CommitLazy hands the batch to the commit loop and waits until it is
// committed locally.
func (s *Store) CommitLazy(ctx context.Context, batch *metastore.Batch) error {
	if batch.Len() == 0 {
		return s.request(ctx, nil)
	}
	return s.request(ctx, &commitRequest{batch: batch, lazy: s.lazy > 0})
}

// Sync waits until what is committed locally is in the object store.
func (s *Store) Sync(ctx context.Context) error {
	// Also without lazy commits: a batch is applied, and visible to
	// readers, before its upload has arrived. The request goes through
	// the loops behind every group that was taken up before it.
	return s.request(ctx, &commitRequest{})
}

// request hands a request to the commit loop and waits for its answer. A nil
// request only checks that the store can be used.
func (s *Store) request(ctx context.Context, req *commitRequest) error {
	if err := s.begin(ctx); err != nil {
		return err
	}
	defer s.mu.RUnlock()
	if req == nil {
		return nil
	}
	req.err = make(chan error, 1)
	select {
	case s.requests <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.err:
		return err
	case <-ctx.Done():
		// The batch is already queued and may still be applied.
		return ctx.Err()
	}
}

// commitLoop is the only goroutine that writes to SQLite, and it decides
// when a sync begins. One sync runs at a time, on a goroutine of its own:
// the loop goes on applying the requests that arrive meanwhile, and answers
// the lazy ones, so that an upload holds up nobody who does not wait for it.
//
// The requests that wait for the object store form the next group. Its sync
// begins when the one under way has returned, and Litestream ships what was
// applied until then as one LTX file. A request is never answered with the
// sync that was under way when it was applied: that sync may have read the
// database before. See models/lazy.qnt.
//
// A group is not answered here: it goes to settleLoop. With a pipeline its
// sync returns when the upload has only begun, so the uploads of several
// groups overlap.
//
// A group that nobody waits for is not synced: its batches go with the next
// sync, which a request that waits for the object store brings, or the time
// that lazy batches may wait.
func (s *Store) commitLoop() {
	defer close(s.settling)
	var (
		// next is the group that the next sync is for: its requests
		// wait for the object store, and its batches are all that were
		// applied since the last sync began.
		next = &group{}
		// due is when the batches of next are synced at the latest, and
		// expired that this time has come.
		timer   *time.Timer
		due     <-chan time.Time
		expired bool
		// syncing is the group whose sync is under way.
		syncing *group
		synced  = make(chan error, 1)
		// failed is why an upload was given up. Its batches are
		// applied and not in S3, and neither is anything after
		// them: no later request is answered as done. See
		// models/lazy.qnt.
		failed error
		open   = true
	)
	for {
		if syncing == nil && failed == nil && (len(next.requests) > 0 || expired || !open && next.batches > 0) {
			g := next
			next = &group{}
			expired = false
			if due != nil {
				timer.Stop()
				due = nil
			}
			s.notePending(g)
			if g.batches == 0 {
				// Nothing was applied since the last sync began,
				// and that sync has returned.
				g.idle = true
				s.settling <- g
				continue
			}
			syncing = g
			go func() { synced <- s.syncUntilDone(context.Background(), &g.uploads) }()
		}
		if !open && syncing == nil {
			return
		}
		requests := s.requests
		if !open {
			requests = nil
		}
		select {
		case req, ok := <-requests:
			if !ok {
				open = false
				break
			}
			var taken []*commitRequest
			taken, open = s.gather(req)
			if failed != nil {
				for _, r := range taken {
					r.err <- failed
				}
				break
			}
			var waiting, lazy []*commitRequest
			batches := 0
			for _, r := range taken {
				if r.batch != nil {
					batches++
				}
				if r.lazy {
					lazy = append(lazy, r)
				} else {
					waiting = append(waiting, r)
				}
			}
			err := s.apply(taken)
			for _, r := range lazy {
				r.err <- err
			}
			if err != nil {
				for _, r := range waiting {
					r.err <- err
				}
				break
			}
			if len(waiting) > 0 {
				s.notePending(next)
			}
			next.requests = append(next.requests, waiting...)
			next.batches += batches
			if next.batches > 0 && due == nil && !expired {
				timer = time.NewTimer(s.lazy)
				due = timer.C
			}
		case <-due:
			due = nil
			expired = true
		case err := <-synced:
			g := syncing
			syncing = nil
			if err != nil {
				// What next holds was applied behind it.
				failed = err
				s.answer(g, err)
				s.answer(next, err)
				next = &group{}
				break
			}
			s.settling <- g
		}
	}
}

// gather returns the requests that one transaction applies: the first, and
// those that have arrived by now, or within the window. It reports false
// when no more requests come.
func (s *Store) gather(first *commitRequest) (_ []*commitRequest, open bool) {
	requests := []*commitRequest{first}
	if s.window > 0 && !first.lazy {
		requests = s.collect(requests)
	}
	for len(requests) < maxGroupSize {
		select {
		case next, ok := <-s.requests:
			if !ok {
				return requests, false
			}
			requests = append(requests, next)
		default:
			return requests, true
		}
	}
	return requests, true
}

// settleLoop answers the groups in the order of their commits, each when it
// and with it all before it have reached the object store.
func (s *Store) settleLoop() {
	defer close(s.done)
	// A group that failed leaves a gap in the replica, behind which
	// nothing can be read: no later group is acknowledged.
	var failed error
	for g := range s.settling {
		err := failed
		if err == nil && !g.idle {
			err = s.settle(&g.uploads)
			failed = err
		}
		if err == nil && !g.idle {
			s.commits.Add(1)
			s.batches.Add(uint64(g.batches))
			if s.onCommit != nil {
				s.onCommit(g.batches, time.Since(g.start))
			}
		}
		s.answer(g, err)
	}
}

func (s *Store) answer(g *group, err error) {
	// Before the callers go on: one that looks at the statistics right
	// after its commit must not see that commit as pending.
	s.endPending(g)
	for _, r := range g.requests {
		r.err <- err
	}
}

// notePending records that a group waits for the object store, from now on.
// Noting a group again changes nothing.
func (s *Store) notePending(g *group) {
	if !g.start.IsZero() {
		return
	}
	g.start = time.Now()
	s.pendingMu.Lock()
	s.pending = append(s.pending, g)
	s.pendingMu.Unlock()
}

// endPending records that the wait of a group is over. A group that was
// never noted is left out.
func (s *Store) endPending(g *group) {
	s.pendingMu.Lock()
	if i := slices.Index(s.pending, g); i >= 0 {
		s.pending = slices.Delete(s.pending, i, i+1)
	}
	s.pendingMu.Unlock()
}

// collect adds to the group the requests that arrive within the window.
func (s *Store) collect(group []*commitRequest) []*commitRequest {
	timer := time.NewTimer(s.window)
	defer timer.Stop()
	for len(group) < maxGroupSize {
		select {
		case next, ok := <-s.requests:
			if !ok {
				return group
			}
			group = append(group, next)
		case <-timer.C:
			return group
		case <-s.closing:
			return group
		}
	}
	return group
}

// Stats describes the commits of a store.
type Stats struct {
	// Commits counts the groups of batches that reached the object
	// store, and Batches the batches in them.
	Commits, Batches uint64
	// SyncRetries counts the uploads that failed and were tried again.
	SyncRetries uint64
	// PendingSince is when the commit in progress began, or zero when
	// none is. A commit that has been pending for long means that the
	// object store cannot be reached, and that everything that changes
	// the file system waits.
	PendingSince time.Time
}

// Stats returns the counts of the store.
func (s *Store) Stats() Stats {
	st := Stats{
		Commits:     s.commits.Load(),
		Batches:     s.batches.Load(),
		SyncRetries: s.syncRetries.Load(),
	}
	s.pendingMu.Lock()
	if len(s.pending) > 0 {
		st.PendingSince = s.pending[0].start
	}
	s.pendingMu.Unlock()
	return st
}

// apply commits the batches of the requests locally, in one transaction.
func (s *Store) apply(requests []*commitRequest) error {
	if s.fenced.Load() {
		return metastore.ErrFenced
	}
	if !slices.ContainsFunc(requests, func(r *commitRequest) bool { return r.batch != nil }) {
		return nil
	}
	// The group outlives the context of any single request.
	ctx := context.Background()
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitestore: begin: %w", err)
	}
	defer tx.Rollback()
	for _, req := range requests {
		if req.batch == nil {
			continue
		}
		if err := applyBatch(ctx, tx, req.batch); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitestore: commit: %w", err)
	}
	return nil
}

const (
	defaultRetryInterval = 100 * time.Millisecond
	maxRetryInterval     = 5 * time.Second
)

// syncUntilDone syncs, and tries again for as long as the object store
// fails. From here on the group is committed locally, where readers see it,
// so reporting a failure would let callers go on with a state that a crash
// can still take back. The callers wait instead, and with them whatever
// they keep locked. Only being fenced or closed ends the wait.
func (s *Store) syncUntilDone(ctx context.Context, u *uploads) error {
	wait := s.retry
	for {
		err := s.sync(ctx, u)
		if err == nil || errors.Is(err, metastore.ErrFenced) {
			return err
		}
		s.syncRetries.Add(1)
		s.logger.Warn("failed to persist a commit, retrying", "error", err, "wait", wait)
		select {
		case <-s.closing:
			return fmt.Errorf("%w before the commit was persisted: %w", metastore.ErrClosed, err)
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
}

func (s *Store) Close(ctx context.Context) error {
	s.closeOnce.Do(func() { close(s.closing) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	close(s.requests)
	<-s.done
	err := s.closeDBs()
	s.removeOwner(ctx)
	return err
}

// removeOwner takes the note of this writer back, so that the next start
// finds nobody.
func (s *Store) removeOwner(ctx context.Context) {
	if s.ownerKey == "" {
		return
	}
	// Whether the note can be deleted or not, it is of no store now.
	writers.Delete(s.writer)
	if err := s.objectStore.Delete(ctx, s.ownerKey); err != nil && !errors.Is(err, objstore.ErrNotFound) {
		s.logger.Warn("failed to take the note of the writer back", "error", err)
	}
	s.ownerKey = ""
}

func (s *Store) closeDBs() error {
	if s.background != nil {
		s.background()
		s.wg.Wait()
	}
	var errs []error
	if s.rdb != nil {
		errs = append(errs, s.rdb.Close())
	}
	if s.wdb != nil {
		errs = append(errs, s.wdb.Close())
	}
	// Every commit has already been synced. Litestream syncs once more on
	// close, which must not hold up the shutdown.
	if s.lsOpen {
		s.lsdb.ShutdownSyncTimeout = 0
		if err := s.lsstore.Close(context.Background()); err != nil && !s.fenced.Load() {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
