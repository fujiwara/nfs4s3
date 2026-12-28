package vfs

import (
	"bytes"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/objstore"
)

// as returns the credentials with what the caller says about waiting.
func as(cred Cred, async Async) Cred {
	cred.Async = async
	return cred
}

// TestAsyncOfACaller: in a file system whose changes wait for S3, those of
// a caller that says otherwise do not, and a crash takes back the latest of
// them. A change of a caller that waits is there after the crash, with the
// changes before it that did not wait.
func TestAsyncOfACaller(t *testing.T) {
	env := newAsyncEnv(t, AsyncNone)
	early := as(alice, AsyncNamespace)
	// The first creation reserves inode numbers, which waits.
	env.create(alice, RootIno, "first", 0o644)
	if env.fs.early.Load() {
		t.Error("a change was acknowledged early before a caller asked for it")
	}

	before := env.puts()
	dir := env.mkdir(early, RootIno, "dir", 0o755)
	env.create(early, dir.Ino, "early", 0o644)
	if n := env.puts() - before; n != 0 {
		t.Errorf("the changes of a caller that does not wait took %d uploads, want none", n)
	}
	env.create(alice, dir.Ino, "waited", 0o644)
	if n := env.puts() - before; n == 0 {
		t.Error("the change of a caller that waits took no upload")
	}
	env.create(early, dir.Ino, "late", 0o644)

	env.takeover()
	if !env.exists(dir.Ino, "waited") {
		t.Error("the change of a caller that waited is missing after a crash")
	}
	if !env.exists(dir.Ino, "early") {
		t.Error("a change before that of a caller that waited is missing after a crash")
	}
	if env.exists(dir.Ino, "late") {
		t.Error("a change that was never uploaded is there after a crash")
	}
	env.checkInvariants()
}

// TestAsyncOfACallerWaitsWhereOthersDoNot is the other way round: in a file
// system whose changes do not wait, those of a caller that says so do.
func TestAsyncOfACallerWaitsWhereOthersDoNot(t *testing.T) {
	for name, async := range map[string]Async{"namespace": AsyncNamespace, "all": AsyncAll} {
		t.Run(name, func(t *testing.T) {
			env := newAsyncEnv(t, async)
			ctx := t.Context()
			waits := as(alice, AsyncNone)
			env.create(alice, RootIno, "first", 0o644)
			env.create(alice, RootIno, "early", 0o644)
			f := env.create(waits, RootIno, "waited", 0o644)
			data := bytes.Repeat([]byte("data"), 100_000)
			if err := env.fs.Write(ctx, waits, f.Ino, 0, data, true); err != nil {
				t.Fatal(err)
			}
			more := bytes.Repeat([]byte("more"), 100_000)
			env.write(waits, f.Ino, uint64(len(data)), more)
			if err := env.fs.Commit(ctx, waits, f.Ino); err != nil {
				t.Fatal(err)
			}
			env.create(alice, RootIno, "late", 0o644)

			env.takeover()
			if !env.exists(RootIno, "early") || !env.exists(RootIno, "waited") {
				t.Fatal("the change of a caller that waited, or one before it, is missing after a crash")
			}
			wantContent(t, env.readAll(alice, f.Ino), append(data, more...))
			if env.exists(RootIno, "late") {
				t.Error("a change that was never uploaded is there after a crash")
			}
			env.checkInvariants()
		})
	}
}

// TestAsyncAllOfACaller: the synchronous writes and the commits of a caller
// with AsyncAll take no upload, in a file system whose changes wait. The
// commit of a caller that waits stores what both wrote to the file.
func TestAsyncAllOfACaller(t *testing.T) {
	env := newAsyncEnv(t, AsyncNone)
	ctx := t.Context()
	early := as(alice, AsyncAll)
	f := env.create(alice, RootIno, "f", 0o644)
	lost := env.create(alice, RootIno, "lost", 0o644)

	// Too large to be stored with the metadata.
	first := bytes.Repeat([]byte("1st "), 100_000)
	before := env.puts()
	for _, ino := range []uint64{f.Ino, lost.Ino} {
		if err := env.fs.Write(ctx, early, ino, 0, first, true); err != nil {
			t.Fatal(err)
		}
		if err := env.fs.Commit(ctx, early, ino); err != nil {
			t.Fatal(err)
		}
	}
	if n := env.puts() - before; n != 0 {
		t.Errorf("the synchronous writes and commits of a caller that does not wait took %d uploads, want none", n)
	}
	wantContent(t, env.readAll(alice, f.Ino), first)

	second := bytes.Repeat([]byte("2nd "), 1000)
	env.write(alice, f.Ino, uint64(len(first)), second)
	env.commit(f.Ino)

	env.takeover()
	wantContent(t, env.readAll(alice, f.Ino), append(first, second...))
	if got := env.attr(lost.Ino).Size; got != 0 {
		t.Errorf("a file that nobody who waits committed holds %d bytes after a crash", got)
	}
	env.checkInvariants()
}

// TestAsyncOfACallerNeedsALazyStore: with a metadata store that cannot
// acknowledge early, the changes of a caller that asks for it wait.
func TestAsyncOfACallerNeedsALazyStore(t *testing.T) {
	env := newEnv(t)
	early := as(alice, AsyncAll)
	env.create(alice, RootIno, "first", 0o644)
	before := env.puts()
	f := env.create(early, RootIno, "f", 0o644)
	if err := env.fs.Write(t.Context(), early, f.Ino, 0, bytes.Repeat([]byte("data"), 100_000), true); err != nil {
		t.Fatal(err)
	}
	if env.puts() == before {
		t.Error("changes took no upload with a metadata store that cannot acknowledge them early")
	}
	if env.fs.early.Load() {
		t.Error("a change counts as acknowledged early")
	}
}

// TestAsyncDefaultAsksTheStoreNothing: where nobody was answered early, a
// commit with nothing to flush does not go to the metadata store to wait
// for such changes.
func TestAsyncDefaultAsksTheStoreNothing(t *testing.T) {
	objs := objstore.NewInject(objstore.NewMemory())
	env := newEnvOn(t, objs, openLazyMeta(t, objs, time.Hour))
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, []byte("data"))
	env.commit(f.Ino)
	env.commit(f.Ino)
	if env.fs.early.Load() {
		t.Error("a change counts as acknowledged early in a file system where every caller waits")
	}
}
