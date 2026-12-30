package sqlitestore

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/s3store"
	"github.com/superfly/ltx"
)

// withNothingOnTheClock keeps Litestream from compacting and from writing
// snapshots by itself, also at its start, and makes a snapshot old enough to
// be removed as soon as there is a newer one.
func withNothingOnTheClock(o *Options) {
	o.noCompactionMonitors = true
	o.Compaction = Compaction{
		Intervals:                []time.Duration{24 * time.Hour, 24 * time.Hour, 24 * time.Hour},
		L0Retention:              time.Nanosecond,
		L0RetentionCheckInterval: 24 * time.Hour,
		SnapshotInterval:         24 * time.Hour,
		SnapshotRetention:        time.Nanosecond,
	}
}

// levelFiles returns the transactions of the files of a level of a writer.
func levelFiles(t *testing.T, store objstore.Store, s *Store, level int) [][2]ltx.TXID {
	t.Helper()
	var all [][2]ltx.TXID
	for obj, err := range store.List(t.Context(), fmt.Sprintf("%s/ltx/%d/", s.root, level)) {
		if err != nil {
			t.Fatal(err)
		}
		name := obj.Key[strings.LastIndex(obj.Key, "/")+1:]
		if lo, hi, err := ltx.ParseFilename(name); err == nil {
			all = append(all, [2]ltx.TXID{lo, hi})
		}
	}
	return all
}

// TestPeriodicSnapshot does what a writer does on the clock when it has run
// for a day: it compacts every level, writes a snapshot, and removes the
// snapshot before and what the new one replaces. The next writer must find
// everything, after a writer on an empty store and after one that took over
// and continues the directory of the writer before. The test calls each step
// itself, in the order of the clock, so that it does not depend on the time.
func TestPeriodicSnapshot(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testPeriodicSnapshot(t, objstore.NewMemory()) })
	// A real server lists in pages and deletes with requests of its own.
	t.Run("S3", func(t *testing.T) {
		srv := s3test.Start(t)
		store, err := s3store.New(t.Context(), s3store.Config{
			Bucket: srv.Bucket, Region: srv.Region, Endpoint: srv.Endpoint, UsePathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		testPeriodicSnapshot(t, store)
	})
}

func testPeriodicSnapshot(t *testing.T, store objstore.Store) {
	ctx := t.Context()
	want := map[string]bool{}
	run := func(name string) {
		t.Helper()
		s := openStore(t, store, withNothingOnTheClock)
		n := 0
		commit := func() {
			for range 20 {
				key := fmt.Sprintf("%s/%04d", name, n)
				mustCommit(t, s, key)
				want[key] = true
				n++
			}
		}
		compact := func() {
			t.Helper()
			for level := 1; level <= 3; level++ {
				if _, err := s.lsdb.Compact(ctx, level); err != nil {
					t.Fatalf("%s: compact into level %d: %v", name, level, err)
				}
			}
		}
		snapshot := func() ltx.TXID {
			t.Helper()
			info, err := s.lsdb.Snapshot(ctx)
			if err != nil {
				t.Fatalf("%s: snapshot: %v", name, err)
			}
			return info.MaxTXID
		}
		snapshots := func() map[ltx.TXID]bool {
			all := map[ltx.TXID]bool{}
			for _, f := range levelFiles(t, store, s, litestream.SnapshotLevel) {
				all[f[1]] = true
			}
			return all
		}

		// Three rounds: what the removal leaves of the lower levels is
		// what the last snapshot that it removes does not have.
		var ends []ltx.TXID
		for range 3 {
			commit()
			compact()
			ends = append(ends, snapshot())
		}
		oldest, older, newest := ends[0], ends[1], ends[2]
		if got := snapshots(); !got[oldest] || !got[older] || !got[newest] {
			t.Fatalf("%s: the snapshots end at %v, want them at %v", name, got, ends)
		}
		if err := s.lsstore.EnforceSnapshotRetention(ctx, s.lsdb); err != nil {
			t.Fatalf("%s: remove what the snapshot replaces: %v", name, err)
		}
		if got := snapshots(); len(got) != 1 || !got[newest] {
			t.Errorf("%s: after the removal the snapshots end at %v, want only the one at %s", name, got, newest)
		}
		for level := 1; level <= 3; level++ {
			files := levelFiles(t, store, s, level)
			if len(files) == 0 {
				t.Errorf("%s: level %d has no file after the removal", name, level)
			}
			for _, f := range files {
				if f[1] < older {
					t.Errorf("%s: level %d still has the file %s-%s, which the snapshots that were removed had", name, level, f[0], f[1])
				}
			}
		}
		// These are on top of the snapshot: some compacted, some not.
		commit()
		compact()
		commit()
		if err := s.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string) {
		t.Helper()
		s := openStore(t, store, withNothingOnTheClock)
		got := map[string]bool{}
		for _, kv := range dump(t, s.Scan) {
			got[string(kv.Key)] = true
		}
		missing := 0
		for key := range want {
			if !got[key] {
				missing++
			}
		}
		if missing > 0 || len(got) != len(want) {
			t.Errorf("%s: the next writer has %d keys, %d of the %d committed are missing", what, len(got), missing, len(want))
		}
		if err := s.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	run("a")
	check("after the snapshots of the first writer")
	// This writer continues the directory of the one before.
	run("b")
	check("after the snapshots of a writer that took over")
}
