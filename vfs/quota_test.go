package vfs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/objstore"
)

var (
	theFS    = Subject{Kind: SubjectFS}
	userA    = Subject{SubjectUser, alice.UID}
	groupA   = Subject{SubjectGroup, alice.GID}
	userB    = Subject{SubjectUser, bob.UID}
	userRoot = Subject{SubjectUser, 0}
)

func (e *testEnv) wantUsage(s Subject, bytes, inodes int64) {
	e.t.Helper()
	q, err := e.fs.QuotaOf(e.t.Context(), s)
	if err != nil {
		e.t.Fatalf("QuotaOf(%s): %v", s, err)
	}
	if want := (Usage{bytes, inodes}); q.Usage != want {
		e.t.Errorf("%s uses %+v, want %+v", s, q.Usage, want)
	}
}

func (e *testEnv) setLimits(s Subject, l Limits) {
	e.t.Helper()
	if err := e.fs.SetLimits(e.t.Context(), s, l); err != nil {
		e.t.Fatalf("SetLimits(%s): %v", s, err)
	}
}

// TestQuotaCounts follows what the subjects use through the changes that
// make it more and less.
func TestQuotaCounts(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	// The root directory.
	env.wantUsage(theFS, 0, 1)
	env.wantUsage(userRoot, 0, 1)

	f := env.create(alice, RootIno, "f", 0o644)
	env.wantUsage(userA, 0, 1)
	env.wantUsage(groupA, 0, 1)
	env.write(alice, f.Ino, 0, pattern(100_000, 1))
	// Buffered, and not in the file yet.
	env.wantUsage(userA, 0, 1)
	env.commit(f.Ino)
	env.wantUsage(userA, 100_000, 1)
	env.wantUsage(groupA, 100_000, 1)
	env.wantUsage(theFS, 100_000, 2)

	// A hole is not counted, and a truncation gives back.
	env.write(alice, f.Ino, 300_000, pattern(1000, 2))
	env.commit(f.Ino)
	env.wantUsage(userA, 101_000, 1)
	env.truncate(alice, f.Ino, 40_000)
	env.wantUsage(userA, 40_000, 1)
	if err := env.fs.Deallocate(ctx, alice, f.Ino, 0, 10_000); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 30_000, 1)

	// Directories, links and attributes are inodes of their owners.
	d := env.mkdir(alice, RootIno, "d", 0o755)
	if _, err := tSymlink(env.fs, ctx, alice, d.Ino, "l", "target"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.SetXattr(ctx, alice, f.Ino, "user.x", []byte("value"), XattrEither); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 30_000, 3)
	// A named attribute and its directory are two inodes of the owner,
	// and what the attribute holds is counted like that of a file.
	ad, err := env.fs.OpenAttr(ctx, alice, d.Ino, true)
	if err != nil {
		t.Fatal(err)
	}
	na, _, err := tCreate(env.fs, ctx, alice, ad.Ino, "attr", 0o644, true)
	if err != nil {
		t.Fatal(err)
	}
	env.write(alice, na.Ino, 0, pattern(5000, 9))
	env.commit(na.Ino)
	env.wantUsage(userA, 35_000, 5)
	if err := tRemove(env.fs, ctx, alice, d.Ino, "l"); err != nil {
		t.Fatal(err)
	}
	if _, err := tSymlink(env.fs, ctx, alice, d.Ino, "l", "target"); err != nil {
		t.Fatal(err)
	}
	// Another name is not another inode.
	if err := tLink(env.fs, ctx, alice, f.Ino, d.Ino, "f2"); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 35_000, 5)

	// What a file holds goes with it to another owner.
	uid, gid := bob.UID, uint32(50)
	if _, err := env.fs.SetAttr(ctx, root, f.Ino, SetAttr{UID: &uid}); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 5000, 4)
	env.wantUsage(userB, 30_000, 1)
	env.wantUsage(groupA, 35_000, 5)
	if _, err := env.fs.SetAttr(ctx, root, f.Ino, SetAttr{GID: &gid}); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(groupA, 5000, 4)
	env.wantUsage(Subject{SubjectGroup, 50}, 30_000, 1)

	// A copy and a clone add what they bring.
	g := env.create(alice, RootIno, "g", 0o644)
	if _, err := env.fs.Copy(ctx, alice, f.Ino, 10_000, g.Ino, 0, 20_000); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 25_000, 5)
	env.checkStore(true)

	// The counts are metadata: they are there after a crash.
	env.crash()
	env.wantUsage(userA, 25_000, 5)
	env.wantUsage(userB, 30_000, 1)
	env.wantUsage(theFS, 55_000, 7)

	// A file is counted until its last name is gone.
	if err := tRemove(env.fs, ctx, root, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userB, 30_000, 1)
	if err := tRemove(env.fs, ctx, alice, d.Ino, "f2"); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userB, 0, 0)
	if err := tRemove(env.fs, ctx, alice, RootIno, "g"); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, d.Ino, "l"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.Rmdir(ctx, alice, RootIno, "d"); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 0, 0)
	env.wantUsage(theFS, 0, 1)
	env.checkStore(true)

	// Only those that use something or have limits are listed.
	env.setLimits(userB, Limits{Bytes: 1 << 20})
	qs, err := env.fs.Quotas(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Quota{
		{Subject: theFS, Usage: Usage{0, 1}},
		{Subject: Subject{SubjectGroup, 0}, Usage: Usage{0, 1}},
		{Subject: userRoot, Usage: Usage{0, 1}},
		{Subject: userB, Limits: Limits{Bytes: 1 << 20}},
	}
	if fmt.Sprint(qs) != fmt.Sprint(want) {
		t.Errorf("Quotas = %+v, want %+v", qs, want)
	}
}

// TestQuotaInodeLimit: who is at the limit of inodes makes no more, of any
// kind, until one is gone.
func TestQuotaInodeLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		subject Subject
		cred    Cred // who is limited
		other   Cred // who is not, or as well for the file system
		want    error
	}{
		{"user", userA, alice, bob, ErrQuota},
		{"group", groupA, alice, bob, ErrQuota},
		// Nobody is above the limit of the file system, root neither.
		{"file system", theFS, root, alice, ErrNoSpace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			ctx := t.Context()
			used, err := env.fs.QuotaOf(ctx, tc.subject)
			if err != nil {
				t.Fatal(err)
			}
			env.setLimits(tc.subject, Limits{Inodes: uint64(used.Usage.Inodes) + 2})
			f := env.create(tc.cred, RootIno, "f1", 0o644)
			env.mkdir(tc.cred, RootIno, "d", 0o755)

			_, _, err = tCreate(env.fs, ctx, tc.cred, RootIno, "f3", 0o644, true)
			wantErr(t, err, tc.want)
			_, err = tMkdir(env.fs, ctx, tc.cred, RootIno, "d3", 0o755)
			wantErr(t, err, tc.want)
			_, err = tSymlink(env.fs, ctx, tc.cred, RootIno, "l3", "x")
			wantErr(t, err, tc.want)
			_, err = tMknod(env.fs, ctx, tc.cred, RootIno, "p3", TypeFIFO, 0o644, 0)
			wantErr(t, err, tc.want)
			_, err = env.fs.CreateUnnamed(ctx, tc.cred, RootIno, 0o600)
			wantErr(t, err, tc.want)
			// The directory of the named attributes is an inode of the
			// owner of the file; an extended attribute is none.
			_, err = env.fs.OpenAttr(ctx, tc.cred, f.Ino, true)
			wantErr(t, err, tc.want)
			if _, err := env.fs.SetXattr(ctx, tc.cred, f.Ino, "user.x", []byte("v"), XattrEither); err != nil {
				t.Errorf("SetXattr at the limit: %v", err)
			}
			// Another name of a file is no inode.
			if err := tLink(env.fs, ctx, tc.cred, f.Ino, RootIno, "f1b"); err != nil {
				t.Errorf("Link at the limit: %v", err)
			}
			_, _, err = tCreate(env.fs, ctx, tc.other, RootIno, "o", 0o644, true)
			if tc.subject == theFS {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Errorf("Create by one who has no limit: %v", err)
			}
			// What was refused left nothing behind.
			if _, err := env.fs.Lookup(ctx, tc.cred, RootIno, "f3"); !errors.Is(err, ErrNotExist) {
				t.Errorf("Lookup of the refused file: %v", err)
			}
			env.checkStore(true)

			if _, err := env.fs.Rmdir(ctx, tc.cred, RootIno, "d"); err != nil {
				t.Fatal(err)
			}
			env.create(tc.cred, RootIno, "f3", 0o644)
			_, _, err = tCreate(env.fs, ctx, tc.cred, RootIno, "f4", 0o644, true)
			wantErr(t, err, tc.want)

			// Without the limit there is room again.
			env.setLimits(tc.subject, Limits{})
			env.create(tc.cred, RootIno, "f4", 0o644)
			env.checkStore(true)
		})
	}
}

// TestQuotaByteLimit: a write that would take the owner of the file above
// the limit is refused when it is made, with what is buffered counted.
func TestQuotaByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		subject Subject
		want    error
	}{
		{"user", userA, ErrQuota},
		{"group", groupA, ErrQuota},
		{"file system", theFS, ErrNoSpace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			ctx := t.Context()
			env.setLimits(tc.subject, Limits{Bytes: 100_000})
			f := env.create(alice, RootIno, "f", 0o644)
			g := env.create(alice, RootIno, "g", 0o644)
			env.write(alice, f.Ino, 0, pattern(60_000, 1))
			// Nothing is in the file yet: what is buffered counts.
			wantErr(t, env.fs.Write(ctx, alice, f.Ino, 60_000, pattern(50_000, 2), false), tc.want)
			wantErr(t, env.fs.Write(ctx, alice, g.Ino, 0, pattern(50_000, 2), false), tc.want)
			env.write(alice, g.Ino, 0, pattern(40_000, 3))
			wantErr(t, env.fs.Write(ctx, alice, g.Ino, 40_000, []byte{1}, false), tc.want)
			// It is the owner of the file who is charged, whoever writes.
			wantErr(t, env.fs.Write(ctx, root, g.Ino, 40_000, []byte{1}, false), tc.want)
			env.commit(f.Ino)
			env.commit(g.Ino)
			env.wantUsage(tc.subject, 100_000, map[bool]int64{true: 3, false: 2}[tc.subject == theFS])
			// Stored now, and still counted once.
			wantErr(t, env.fs.Write(ctx, alice, g.Ino, 40_000, []byte{1}, false), tc.want)
			// What is in the file already is written again freely.
			env.write(alice, f.Ino, 10_000, pattern(50_000, 4))
			env.commit(f.Ino)
			env.checkStore(true)

			// A copy and a clone that bring too much are refused.
			h := env.create(bob, RootIno, "h", 0o666)
			if tc.subject != theFS {
				env.write(bob, h.Ino, 0, pattern(8192, 5))
				env.commit(h.Ino)
				_, err := env.fs.Copy(ctx, alice, h.Ino, 0, g.Ino, 40_000, 8192)
				wantErr(t, err, tc.want)
				wantErr(t, env.fs.Clone(ctx, alice, h.Ino, 0, g.Ino, 65536, 8192), tc.want)
				if attr, err := env.fs.GetAttr(ctx, g.Ino); err != nil || attr.Size != 40_000 {
					t.Errorf("the file after a refused copy: size %d, %v", attr.Size, err)
				}
				// And so is a file of another that is given to them.
				uid, gid := alice.UID, alice.GID
				_, err = env.fs.SetAttr(ctx, root, h.Ino, SetAttr{UID: &uid, GID: &gid})
				wantErr(t, err, tc.want)
				if attr, err := env.fs.GetAttr(ctx, h.Ino); err != nil || attr.UID != bob.UID {
					t.Errorf("the file after a refused change of owner: owner %d, %v", attr.UID, err)
				}
			} else {
				wantErr(t, env.fs.Write(ctx, bob, h.Ino, 0, []byte{1}, false), tc.want)
			}
			env.checkStore(true)

			// What a truncation gives back can be written again.
			env.truncate(alice, f.Ino, 20_000)
			env.write(alice, g.Ino, 40_000, pattern(40_000, 6))
			wantErr(t, env.fs.Write(ctx, alice, g.Ino, 80_000, []byte{1}, false), tc.want)
			env.commit(g.Ino)
			env.wantUsage(tc.subject, 100_000, map[bool]int64{true: 4, false: 2}[tc.subject == theFS])
			env.checkStore(true)
		})
	}
}

// TestQuotaBufferDiscarded: what was reserved for buffered writes is given
// back when they are never stored.
func TestQuotaBufferDiscarded(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.setLimits(userA, Limits{Bytes: 100_000})
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(100_000, 1))
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	g := env.create(alice, RootIno, "g", 0o644)
	env.write(alice, g.Ino, 0, pattern(100_000, 2))
	// Truncated away before the flush.
	env.truncate(alice, g.Ino, 0)
	env.commit(g.Ino)
	env.write(alice, g.Ino, 0, pattern(100_000, 3))
	env.commit(g.Ino)
	env.wantUsage(userA, 100_000, 1)
	env.checkStore(true)
}

// TestQuotaSparse: a write into a hole adds to what the file holds, and
// one over what is buffered or stored already does not.
func TestQuotaSparse(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.setLimits(userA, Limits{Bytes: 100_000})
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 1_000_000, []byte{1})
	env.commit(f.Ino)
	// Below the end of the file, and more than the owner may have.
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 0, pattern(100_000, 1), false), ErrQuota)
	env.write(alice, f.Ino, 0, pattern(60_000, 1))
	// The same bytes again are no more bytes, buffered or stored.
	env.write(alice, f.Ino, 0, pattern(60_000, 2))
	env.write(alice, f.Ino, 30_000, pattern(60_000, 3))
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 500_000, pattern(10_000, 4), false), ErrQuota)
	env.commit(f.Ino)
	env.write(alice, f.Ino, 0, pattern(90_000, 5))
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 500_000, pattern(10_000, 4), false), ErrQuota)
	env.write(alice, f.Ino, 500_000, pattern(9_999, 4))
	env.commit(f.Ino)
	env.wantUsage(userA, 100_000, 1)

	// Buffered writes that a truncation drops in part give back that
	// part.
	env.truncate(alice, f.Ino, 0)
	g := env.create(alice, RootIno, "g", 0o644)
	env.write(alice, f.Ino, 0, pattern(100_000, 6))
	env.truncate(alice, f.Ino, 10_000)
	env.write(alice, g.Ino, 0, pattern(90_000, 7))
	wantErr(t, env.fs.Write(ctx, alice, g.Ino, 90_000, []byte{1}, false), ErrQuota)
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 100_000, 2)
	env.checkStore(true)
}

// usageReads counts how often what the subjects use is read.
type usageReads struct {
	metastore.Store
	n atomic.Int64
}

func (s *usageReads) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	if len(keys) > 0 && keys[0][0] == kindQuota {
		s.n.Add(1)
	}
	return s.Store.MultiGet(ctx, keys)
}

// TestQuotaReservedAhead: a file that is written reserves ahead, so that
// its writes do not each read what its owners use; and what it has
// reserved and not used is there for others.
func TestQuotaReservedAhead(t *testing.T) {
	disk := memstore.NewDisk()
	meta := &usageReads{Store: memstore.Open(disk)}
	env := newEnvOn(t, objstore.NewInject(objstore.NewMemory()), meta)
	ctx := t.Context()
	env.setLimits(userA, Limits{Bytes: 1_000_000})
	env.setLimits(theFS, Limits{Bytes: 1 << 40})
	f := env.create(alice, RootIno, "f", 0o644)
	g := env.create(alice, RootIno, "g", 0o644)
	h := env.create(bob, RootIno, "h", 0o644)
	env.write(bob, h.Ino, 0, pattern(900_000, 1))
	env.commit(h.Ino)

	meta.n.Store(0)
	for i := range 100 {
		env.write(alice, f.Ino, uint64(i)*1000, pattern(1000, 2))
	}
	// One read for each of the two limits is what the first write
	// needs, and so do those after it when what it reserved is used
	// up: a 64th of what was left then, which is 14 of the writes.
	if n := meta.n.Load(); n > 2*8 {
		t.Errorf("100 writes read what the owners use %d times", n)
	}
	// All that is left, to the byte: with what the file has not used.
	if _, err := env.fs.Copy(ctx, alice, h.Ino, 0, g.Ino, 0, 900_000); err != nil {
		t.Errorf("a copy of all that the quota has left: %v", err)
	}
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 100_000, []byte{1}, false), ErrQuota)
	env.truncate(alice, g.Ino, 0)
	env.write(alice, f.Ino, 100_000, pattern(1000, 3))
	// And so for another file that is written.
	env.write(alice, g.Ino, 0, pattern(899_000, 4))
	wantErr(t, env.fs.Write(ctx, alice, g.Ino, 899_000, []byte{1}, false), ErrQuota)
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	env.wantUsage(userA, 1_000_000, 2)
	env.checkStore(true)

	// What a file has reserved ahead is given back when its writes are
	// stored: the check finds nothing reserved.
	env.truncate(alice, g.Ino, 0)
	env.write(alice, f.Ino, 101_000, pattern(1000, 5))
	if got := env.fs.quota.reserved[userA].Bytes; got <= 1000 {
		t.Errorf("%d bytes are reserved for a write of 1000 with room ahead", got)
	}
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	env.checkStore(true)
}

// TestQuotaConcurrent: changes that are made together do not take a
// subject above its limit together.
func TestQuotaConcurrent(t *testing.T) {
	const workers, limit = 8, 20
	env := newEnv(t)
	ctx := t.Context()
	env.setLimits(userA, Limits{Inodes: limit, Bytes: limit * 1000})
	d := env.mkdir(alice, RootIno, "d", 0o755)
	f := env.create(alice, RootIno, "f", 0o644)
	var created, written atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range 10 {
				_, _, err := tCreate(env.fs, ctx, alice, d.Ino, fmt.Sprintf("f-%d-%d", w, i), 0o644, true)
				switch {
				case err == nil:
					created.Add(1)
				case !errors.Is(err, ErrQuota):
					t.Errorf("Create: %v", err)
				}
				// Each worker appends to its own part of one file.
				err = env.fs.Write(ctx, alice, f.Ino, uint64(w*1_000_000+i*500), pattern(500, byte(w)), false)
				switch {
				case err == nil:
					written.Add(500)
				case !errors.Is(err, ErrQuota):
					t.Errorf("Write: %v", err)
				}
			}
		})
	}
	wg.Wait()
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	q, err := env.fs.QuotaOf(ctx, userA)
	if err != nil {
		t.Fatal(err)
	}
	if q.Usage.Inodes > limit || q.Usage.Inodes != created.Load()+2 {
		t.Errorf("%d inodes after %d creates, with a limit of %d", q.Usage.Inodes, created.Load(), limit)
	}
	if q.Usage.Bytes > limit*1000 || q.Usage.Bytes != written.Load() {
		t.Errorf("%d bytes after %d were written, with a limit of %d", q.Usage.Bytes, written.Load(), limit*1000)
	}
	// What is left of the limit is there for those that come after.
	for i := q.Usage.Inodes; i < limit; i++ {
		env.create(alice, d.Ino, fmt.Sprintf("more-%d", i), 0o644)
	}
	_, _, err = tCreate(env.fs, ctx, alice, d.Ino, "one too many", 0o644, true)
	wantErr(t, err, ErrQuota)
	env.checkStore(true)
}

type limiterFunc func(Subject) Limits

func (f limiterFunc) Limits(_ context.Context, s Subject) (Limits, error) { return f(s), nil }

// TestQuotaLimiter: the limits are those of the Limiter of the options,
// and not those that were set.
func TestQuotaLimiter(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.Limiter = limiterFunc(func(s Subject) Limits {
			if s.Kind == SubjectUser && s.ID != 0 {
				return Limits{Inodes: 1}
			}
			return Limits{}
		})
	})
	ctx := t.Context()
	env.setLimits(userB, Limits{Inodes: 100})
	for _, cred := range []Cred{alice, bob} {
		env.create(cred, RootIno, fmt.Sprintf("f-%d", cred.UID), 0o644)
		_, _, err := tCreate(env.fs, ctx, cred, RootIno, fmt.Sprintf("g-%d", cred.UID), 0o644, true)
		wantErr(t, err, ErrQuota)
	}
	env.create(root, RootIno, "r1", 0o644)
	env.create(root, RootIno, "r2", 0o644)

	failing := errors.New("no answer")
	env.opts.Limiter = limiterFunc(nil)
	env.reopen()
	env.fs.quota.limiter = limiterErr{failing}
	_, _, err := tCreate(env.fs, ctx, alice, RootIno, "x", 0o644, true)
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, failing) {
		t.Errorf("Create with a limiter that fails: %v", err)
	}
}

type limiterErr struct{ err error }

func (l limiterErr) Limits(context.Context, Subject) (Limits, error) { return Limits{}, l.err }

// TestQuotaSnapshots: the file system has as many snapshots as it may.
func TestQuotaSnapshots(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.setLimits(theFS, Limits{Snapshots: 2})
	first, err := env.fs.CreateSnapshot(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.CreateSnapshot(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.CreateSnapshot(ctx, "three"); !errors.Is(err, ErrQuota) || errors.Is(err, ErrUnavailable) {
		t.Errorf("a third snapshot with a limit of two: %v", err)
	}
	if err := env.fs.DeleteSnapshot(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.CreateSnapshot(ctx, "three"); err != nil {
		t.Errorf("a snapshot after one was deleted: %v", err)
	}
}

func TestQuotaSetLimits(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	for _, tc := range []struct {
		s Subject
		l Limits
	}{
		{Subject{SubjectFS, 1}, Limits{Bytes: 1}},
		{Subject{'x', 0}, Limits{Bytes: 1}},
		{userA, Limits{Snapshots: 1}},
	} {
		wantErr(t, env.fs.SetLimits(ctx, tc.s, tc.l), ErrInvalid)
	}
	limits := Limits{Bytes: 1 << 40, Inodes: 1000}
	env.setLimits(userA, limits)
	env.setLimits(theFS, Limits{Snapshots: 3})
	// They are metadata, and there after a restart.
	env.reopen()
	if q, err := env.fs.QuotaOf(ctx, userA); err != nil || q.Limits != limits {
		t.Errorf("the limits after a restart: %+v, %v", q.Limits, err)
	}
	if q, err := env.fs.QuotaOf(ctx, theFS); err != nil || q.Limits != (Limits{Snapshots: 3}) {
		t.Errorf("the limits of the file system after a restart: %+v, %v", q.Limits, err)
	}
	env.setLimits(userA, Limits{})
	env.reopen()
	if q, err := env.fs.QuotaOf(ctx, userA); err != nil || q.Limits != (Limits{}) {
		t.Errorf("limits that were taken away, after a restart: %+v, %v", q.Limits, err)
	}
	env.checkStore(true)
}

// newPlainEnv returns a file system that does not count what is used, as
// one is that was made without being told to.
func newPlainEnv(t *testing.T) *testEnv {
	t.Helper()
	disk := memstore.NewDisk()
	meta := memstore.Open(disk)
	if err := Mkfs(t.Context(), meta, MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	env := &testEnv{t: t, objs: objstore.NewInject(objstore.NewMemory()), meta: meta, disk: disk,
		opts: Options{FSID: "fs-test", DisableRootSquash: true, FlushInterval: -1, GCInterval: -1}}
	env.open()
	return env
}

// TestQuotaInit: a file system that did not count is counted, and limited
// from then on; counts that are wrong are found by the check and put right
// by counting again.
func TestQuotaInit(t *testing.T) {
	ctx := t.Context()
	env := newPlainEnv(t)
	meta, objs := env.meta, env.objs
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(50_000, 1))
	env.mkdir(bob, RootIno, "d", 0o755)
	if _, err := env.fs.Quotas(ctx); !errors.Is(err, ErrNoQuota) {
		t.Errorf("Quotas of a file system that does not count: %v", err)
	}
	wantErr(t, env.fs.SetLimits(ctx, userA, Limits{Inodes: 1}), ErrNoQuota)
	if st, err := env.fs.StatFSFor(ctx, &alice); err != nil || st.FilesTotal != 1<<32 {
		t.Errorf("StatFSFor = %+v, %v", st, err)
	}
	if report := env.checkStore(true); report.Counted {
		t.Error("the check says that the file system counts")
	}
	if err := env.fs.Close(ctx); err != nil {
		t.Fatal(err)
	}

	stats, err := InitQuota(ctx, meta)
	if want := (QuotaStats{Inodes: 3, Bytes: 50_000, Subjects: 7}); err != nil || stats != want {
		t.Errorf("InitQuota = %+v, %v, want %+v", stats, err, want)
	}
	env.open()
	env.wantUsage(userA, 50_000, 1)
	env.wantUsage(userB, 0, 1)
	env.wantUsage(theFS, 50_000, 3)
	env.setLimits(userA, Limits{Inodes: 1})
	_, _, err = tCreate(env.fs, ctx, alice, RootIno, "g", 0o644, true)
	wantErr(t, err, ErrQuota)
	if report := env.checkStore(true); !report.Counted || report.QuotaSubjects != 7 {
		t.Errorf("the check: counted %v, %d subjects", report.Counted, report.QuotaSubjects)
	}
	if err := env.fs.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Counts that are wrong, and one of somebody who owns nothing.
	var b metastore.Batch
	b.Add(quotaKey(quotaBytes, userA), 1)
	b.Add(quotaKey(quotaInodes, Subject{SubjectUser, 4242}), 1)
	if err := meta.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	report, err := Check(ctx, meta, objs, CheckOptions{FSID: "fs-test"})
	if err != nil || len(report.Problems) != 2 {
		t.Errorf("the check of wrong counts: %v, %v", report.Problems, err)
	}
	if _, err := InitQuota(ctx, meta); err != nil {
		t.Fatal(err)
	}
	env.open()
	env.wantUsage(userA, 50_000, 1)
	env.wantUsage(Subject{SubjectUser, 4242}, 0, 0)
	// The limits that were set are kept.
	_, _, err = tCreate(env.fs, ctx, alice, RootIno, "g", 0o644, true)
	wantErr(t, err, ErrQuota)
	env.checkStore(true)
}

// TestQuotaStatFS: the limits are the size that the file system reports,
// those of a user and a group where the clients are all that user.
func TestQuotaStatFS(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(100_000, 1))
	env.commit(f.Ino)
	want := func(cred *Cred, want StatFS) {
		t.Helper()
		got, err := env.fs.StatFSFor(ctx, cred)
		if err != nil || got != want {
			t.Errorf("StatFSFor(%v) = %+v, %v, want %+v", cred, got, err, want)
		}
	}
	// Without limits: what is counted is what is used.
	want(nil, StatFS{BytesTotal: UnlimitedBytes, BytesFree: UnlimitedBytes - 100_000, FilesTotal: 1 << 32, FilesFree: 1 << 32})
	env.setLimits(theFS, Limits{Bytes: 1_000_000, Inodes: 10})
	want(nil, StatFS{BytesTotal: 1_000_000, BytesFree: 900_000, FilesTotal: 10, FilesFree: 8})
	want(&bob, StatFS{BytesTotal: 1_000_000, BytesFree: 900_000, FilesTotal: 10, FilesFree: 8})
	env.setLimits(userA, Limits{Bytes: 300_000})
	env.setLimits(groupA, Limits{Inodes: 4})
	want(&alice, StatFS{BytesTotal: 300_000, BytesFree: 200_000, FilesTotal: 4, FilesFree: 3})
	want(nil, StatFS{BytesTotal: 1_000_000, BytesFree: 900_000, FilesTotal: 10, FilesFree: 8})
	// A limit above that of the file system is not its size, and one that
	// is used up leaves nothing.
	env.setLimits(userA, Limits{Bytes: 2_000_000})
	want(&alice, StatFS{BytesTotal: 1_000_000, BytesFree: 900_000, FilesTotal: 4, FilesFree: 3})
	env.setLimits(userA, Limits{Bytes: 50_000})
	want(&alice, StatFS{BytesTotal: 50_000, BytesFree: 0, FilesTotal: 4, FilesFree: 3})
	if got, err := env.fs.StatFS(ctx); err != nil || got.BytesTotal != 1_000_000 {
		t.Errorf("StatFS = %+v, %v", got, err)
	}
}
