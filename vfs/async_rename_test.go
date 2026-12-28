package vfs

import (
	"bytes"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
)

// TestAsyncRenameOverKeepsADocument: a file that is written and renamed over
// another, as a program saves a document, is the old one or the new one
// after a crash, in every mode.
func TestAsyncRenameOverKeepsADocument(t *testing.T) {
	for name, async := range map[string]Async{"namespace": AsyncNamespace, "all": AsyncAll} {
		t.Run(name, func(t *testing.T) {
			env := newAsyncEnv(t, async)
			ctx := t.Context()
			// Too large to be stored with the metadata.
			old, saved := bytes.Repeat([]byte("old "), 100_000), bytes.Repeat([]byte("new "), 100_000)
			doc := env.create(alice, RootIno, "doc", 0o644)
			if err := env.fs.Write(ctx, alice, doc.Ino, 0, old, false); err != nil {
				t.Fatal(err)
			}
			if err := env.fs.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			tmp := env.create(alice, RootIno, "tmp", 0o644)
			if err := env.fs.Write(ctx, alice, tmp.Ino, 0, saved, false); err != nil {
				t.Fatal(err)
			}
			// The program closes the file, or syncs it.
			if err := env.fs.Commit(ctx, Cred{}, tmp.Ino); err != nil {
				t.Fatal(err)
			}
			if err := tRename(env.fs, ctx, alice, RootIno, "tmp", RootIno, "doc"); err != nil {
				t.Fatal(err)
			}
			// The metadata reaches the object store, as it does by its
			// timer, and the server dies before it uploads the data.
			if err := env.meta.(metastore.Syncer).Sync(ctx); err != nil {
				t.Fatal(err)
			}
			env.takeover()
			got := env.readAll(alice, env.lookup(alice, RootIno, "doc").Ino)
			if !bytes.Equal(got, old) && !bytes.Equal(got, saved) {
				t.Errorf("the document holds %d bytes that are neither the old content nor the new", len(got))
			}
			env.checkInvariants()
		})
	}
}

// TestAsyncRenameOverUploads counts what a rename waits for when every
// change is answered early: the upload of the data of a file that replaces
// another, and nothing else.
func TestAsyncRenameOverUploads(t *testing.T) {
	env := newAsyncEnv(t, AsyncAll)
	ctx := t.Context()
	data := bytes.Repeat([]byte("data"), 100_000)
	write := func(name string) {
		t.Helper()
		f := env.create(alice, RootIno, name, 0o644)
		if err := env.fs.Write(ctx, alice, f.Ino, 0, data, false); err != nil {
			t.Fatal(err)
		}
	}
	rename := func(from, to string) int64 {
		t.Helper()
		before := env.puts()
		if err := tRename(env.fs, ctx, alice, RootIno, from, RootIno, to); err != nil {
			t.Fatal(err)
		}
		return env.puts() - before
	}
	write("doc")
	write("tmp")
	if n := rename("tmp", "doc"); n != 1 {
		t.Errorf("a rename of a written file over another took %d uploads, want 1: its data", n)
	}
	write("other")
	if n := rename("other", "new"); n != 0 {
		t.Errorf("a rename of a written file that replaces nothing took %d uploads, want none", n)
	}
	// "doc" has nothing buffered now.
	if n := rename("doc", "new"); n != 0 {
		t.Errorf("a rename of a flushed file over another took %d uploads, want none", n)
	}
	wantContent(t, env.readAll(alice, env.lookup(alice, RootIno, "new").Ino), data)
}
