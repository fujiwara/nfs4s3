package sqlitestore

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/benbjohnson/litestream"
)

// noSnapshotOnTheClock is the interval of snapshots that Litestream gets.
// Litestream writes a snapshot when a level has none that is younger than
// the last multiple of the interval, counted on the wall clock: every writer
// with the same interval writes at the same instant, and with a day that is
// the whole database of every file system at 00:00 UTC. With this interval
// Litestream writes the snapshot that a directory without one needs, and no
// other. The store writes those on the clock itself.
const noSnapshotOnTheClock = 100 * 365 * 24 * time.Hour

// snapshotNow is the level that asks Litestream for a snapshot whatever the
// time is, if there are transactions that the last one does not have.
var snapshotNow = &litestream.CompactionLevel{Level: litestream.SnapshotLevel, Interval: time.Nanosecond}

// snapshotLoop writes a snapshot every interval and removes what its
// retention expires. The first comes at a time within the interval that
// each writer chooses by chance, so that the writers of many file systems
// on one object store do not upload their databases together, also when
// they started together.
func (s *Store) snapshotLoop(ctx context.Context, interval time.Duration) {
	wait := firstSnapshotWait(interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.snapshotTimer(wait):
		}
		if err := s.snapshot(ctx); err != nil {
			if ctx.Err() == nil && !s.fenced.Load() {
				s.logger.Error("failed to write the periodic snapshot of the metadata", "error", err)
			}
			return
		}
		wait = interval
	}
}

// snapshot writes a snapshot, unless the last one has every transaction,
// and removes the snapshots that are older than the retention with what
// they alone were needed for. A failure is tried again: without the
// snapshot a restore reads more, and nothing is lost.
func (s *Store) snapshot(ctx context.Context) error {
	wait := s.retry
	for {
		info, err := s.lsstore.CompactDB(ctx, s.lsdb, snapshotNow)
		switch {
		case err == nil:
			s.logger.Info("wrote a snapshot of the metadata", "txid", info.MaxTXID.String(), "bytes", info.Size)
		case errors.Is(err, litestream.ErrNoCompaction), errors.Is(err, litestream.ErrCompactionTooEarly):
			err = nil
		}
		if err == nil {
			err = s.lsstore.EnforceSnapshotRetention(ctx, s.lsdb)
		}
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.fenced.Load() {
			return err
		}
		// A compaction that is under way has its turn first, and is
		// nothing to warn of.
		if !errors.Is(err, litestream.ErrMaintenanceBusy) && !errors.Is(err, litestream.ErrDBNotReady) {
			s.logger.Warn("failed to write the periodic snapshot of the metadata, retrying", "error", err, "wait", wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
}

// snapshotTimer returns what the loop waits for.
func (s *Store) snapshotTimer(wait time.Duration) <-chan time.Time {
	if s.snapshotTick != nil {
		return s.snapshotTick(wait)
	}
	return time.After(wait)
}

// firstSnapshotWait draws the wait of a writer for its first periodic
// snapshot: at least a twenty-fourth of the interval, an hour of a day, and
// less than the interval. A writer writes a snapshot into its directory
// when it starts; one right after it would be the database uploaded twice.
func firstSnapshotWait(interval time.Duration) time.Duration {
	least := interval / 24
	return least + rand.N(interval-least)
}
