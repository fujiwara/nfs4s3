package vfs

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

// TestCheck damages a sound file system in one way at a time and checks
// that Check says so, and says nothing about a file system left alone.
func TestCheck(t *testing.T) {
	type fixture struct {
		env        *testEnv
		file, dir  Attr // /file, /dir
		sub, inner Attr // /dir/sub, /dir/sub/inner
		segment    segment.ID
	}
	build := func(t *testing.T) *fixture {
		env := newEnv(t)
		f := &fixture{env: env}
		f.file = env.create(alice, RootIno, "file", 0o644)
		env.write(alice, f.file.Ino, 0, pattern(20_000, 1))
		env.write(alice, f.file.Ino, 30_000, pattern(100, 2)) // inline, after a hole
		env.commit(f.file.Ino)
		f.dir = env.mkdir(alice, RootIno, "dir", 0o755)
		f.sub = env.mkdir(alice, f.dir.Ino, "sub", 0o755)
		f.inner = env.create(alice, f.sub.Ino, "inner", 0o644)
		if _, err := env.fs.Link(t.Context(), alice, f.file.Ino, f.dir.Ino, "link"); err != nil {
			t.Fatal(err)
		}
		for _, kv := range env.scanAll(extentPrefix(f.file.Ino)) {
			off, _ := parseExtentKey(kv.Key)
			if e, err := decodeExtent(off, kv.Value); err == nil && !e.inline() {
				f.segment = e.Segment
			}
		}
		return f
	}
	commit := func(t *testing.T, f *fixture, fn func(b *metastore.Batch)) {
		t.Helper()
		var b metastore.Batch
		fn(&b)
		if err := f.env.meta.Commit(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
	}
	editInode := func(t *testing.T, f *fixture, ino uint64, fn func(n *inode)) {
		t.Helper()
		n, err := f.env.fs.getInode(t.Context(), ino)
		if err != nil {
			t.Fatal(err)
		}
		fn(n)
		commit(t, f, func(b *metastore.Batch) { putInode(b, n) })
	}
	check := func(t *testing.T, f *fixture) *CheckReport {
		t.Helper()
		report, err := Check(t.Context(), f.env.meta, f.env.objs, CheckOptions{FSID: f.env.opts.FSID, VerifyData: true})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}

	t.Run("sound", func(t *testing.T) {
		f := build(t)
		r := check(t, f)
		if !r.OK() {
			t.Errorf("problems in a sound file system: %q", r.Problems)
		}
		if r.Directories != 3 || r.Files != 2 || r.Extents != 2 || r.Segments != 1 || r.LiveBytes != 20_000 ||
			r.InlineBytes != 100 || r.UnaccountedBytes != 0 || r.StrayObjects != 0 || r.MaxExtents != 2 || r.MaxExtentsIno != f.file.Ino {
			t.Errorf("report: %+v", r)
		}
		if !strings.Contains(r.String(), "0 problems") {
			t.Errorf("summary: %s", r)
		}
	})

	damages := []struct {
		name   string
		damage func(t *testing.T, f *fixture)
		want   string
		// shallow says that the check finds it without reading the
		// segments.
		shallow bool
	}{
		{"inode deleted", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Delete(inodeKey(f.inner.Ino)) })
		}, "which does not exist", true},
		{"link count", func(t *testing.T, f *fixture) {
			editInode(t, f, f.file.Ino, func(n *inode) { n.Nlink = 1 })
		}, "has link count 1, want 2", true},
		{"link count of a directory", func(t *testing.T, f *fixture) {
			editInode(t, f, f.dir.Ino, func(n *inode) { n.Nlink = 2 })
		}, "has link count 2, want 3", true},
		{"entry deleted", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Delete(direntKey(f.sub.Ino, "inner")) })
		}, "has no name", true},
		{"entry of the wrong type", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) {
				b.Put(direntKey(f.sub.Ino, "inner"), dirent{Ino: f.inner.Ino, Type: TypeDirectory}.encode())
			})
		}, "says type", true},
		{"entry in a file", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) {
				b.Put(direntKey(f.file.Ino, "x"), dirent{Ino: f.inner.Ino, Type: TypeRegular}.encode())
			})
		}, "which is not a directory", true},
		{"wrong parent", func(t *testing.T, f *fixture) {
			editInode(t, f, f.sub.Ino, func(n *inode) { n.Parent = RootIno })
		}, "says its parent is", true},
		{"loop of directories", func(t *testing.T, f *fixture) {
			// Move /dir into its own child /dir/sub.
			commit(t, f, func(b *metastore.Batch) {
				b.Delete(direntKey(RootIno, "dir"))
				b.Put(direntKey(f.sub.Ino, "dir"), dirent{Ino: f.dir.Ino, Type: TypeDirectory}.encode())
			})
			editInode(t, f, f.dir.Ino, func(n *inode) { n.Parent = f.sub.Ino })
			editInode(t, f, f.sub.Ino, func(n *inode) { n.Nlink = 3 })
			editInode(t, f, RootIno, func(n *inode) { n.Nlink = 2 })
		}, "cannot be reached from the root", true},
		{"mark on a file with names", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Put(orphanKey(f.inner.Ino), nil) })
		}, "marked as removed while open, but has link count", true},
		{"mark without a file", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Put(orphanKey(9999), nil) })
		}, "marked as removed while open, but does not exist", true},
		{"inode counter", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Put(keyNextIno, binary.BigEndian.AppendUint64(nil, 2)) })
		}, "the inode counter is at 2", true},
		{"size below the extents", func(t *testing.T, f *fixture) {
			editInode(t, f, f.file.Ino, func(n *inode) { n.Size = 10_000 })
		}, "exceeds its size", true},
		{"extent of a directory", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) {
				b.Put(extentKey(f.dir.Ino, 0), (&extent{Length: 3, Inline: []byte("abc")}).encode())
			})
		}, "which is not a regular file", true},
		{"overlapping extents", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) {
				b.Put(extentKey(f.file.Ino, 100), (&extent{Length: 3, Inline: []byte("abc")}).encode())
			})
		}, "overlaps", true},
		{"damaged extent", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Put(extentKey(f.file.Ino, 0), []byte{9, 9}) })
		}, "cannot be decoded", true},
		{"segment without a record", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) { b.Delete(segmentKey(f.segment)) })
		}, "which has no record", true},
		{"too many bytes freed", func(t *testing.T, f *fixture) {
			commit(t, f, func(b *metastore.Batch) {
				b.Put(segmentFreeKey(f.segment, segment.NewID()), encodeSegmentFree(1))
			})
		}, "exceed its", true},
		{"object deleted", func(t *testing.T, f *fixture) {
			if err := f.env.objs.Delete(t.Context(), segment.Key(f.env.opts.FSID, f.segment)); err != nil {
				t.Fatal(err)
			}
		}, "does not exist", true},
		{"object cut short", func(t *testing.T, f *fixture) {
			rewriteObject(t, f.env.objs, segment.Key(f.env.opts.FSID, f.segment), func(b []byte) []byte { return b[:1000] })
		}, "but the object has", true},
		{"object with a flipped bit", func(t *testing.T, f *fixture) {
			rewriteObject(t, f.env.objs, segment.Key(f.env.opts.FSID, f.segment), func(b []byte) []byte {
				b[len(b)/2] ^= 1
				return b
			})
		}, "is damaged", false},
		{"object that is no segment", func(t *testing.T, f *fixture) {
			if _, err := f.env.objs.Put(t.Context(), f.env.opts.FSID+"/seg/00/junk", strings.NewReader("x"), objstore.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}, "is not a segment", true},
	}
	for _, d := range damages {
		t.Run(d.name, func(t *testing.T) {
			f := build(t)
			d.damage(t, f)
			found := func(r *CheckReport) bool {
				for _, p := range r.Problems {
					// Reading a segment finds whatever is wrong
					// with it as damage.
					if strings.Contains(p, d.want) || r.deep && strings.Contains(p, "is damaged") {
						return true
					}
				}
				return false
			}
			r := check(t, f)
			if !found(r) {
				t.Errorf("no problem that says %q; got %q", d.want, r.Problems)
			}
			shallow, err := Check(t.Context(), f.env.meta, f.env.objs, CheckOptions{FSID: f.env.opts.FSID})
			if err != nil {
				t.Fatal(err)
			}
			if found(shallow) != d.shallow {
				t.Errorf("without reading the segments: found=%v, want %v; got %q", !d.shallow, d.shallow, shallow.Problems)
			}
		})
	}

	// What a stop at a bad moment leaves behind is counted, and is not
	// a problem.
	t.Run("leftovers of a crash", func(t *testing.T) {
		f := build(t)
		env := f.env
		// A file removed while it is open stays until it is closed.
		if err := env.fs.Hold(t.Context(), f.inner.Ino); err != nil {
			t.Fatal(err)
		}
		if _, err := env.fs.Remove(t.Context(), alice, f.sub.Ino, "inner"); err != nil {
			t.Fatal(err)
		}
		// A segment that was uploaded and never committed.
		w, err := segment.NewWriter(env.opts.FSID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Append(77, 0, pattern(5000, 3)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Upload(t.Context(), env.objs); err != nil {
			t.Fatal(err)
		}
		// A segment of which one flush was committed and another not.
		commit(t, f, func(b *metastore.Batch) {
			b.Put(segmentKey(f.segment), encodeSegmentInfo(20_000+333, 1))
		})
		// A file that was overwritten entirely.
		env.write(alice, f.file.Ino, 0, pattern(20_000, 9))
		env.commit(f.file.Ino)

		r := check(t, f)
		if !r.OK() {
			t.Errorf("problems: %q", r.Problems)
		}
		if r.Unlinked != 1 || r.StrayObjects != 1 || r.UnaccountedBytes != 333 || r.DeadSegments != 1 || r.Segments != 2 {
			t.Errorf("report: %+v", r)
		}
	})

	t.Run("limit of problems", func(t *testing.T) {
		f := build(t)
		commit(t, f, func(b *metastore.Batch) {
			for i := range uint64(50) {
				b.Put(orphanKey(5000+i), nil)
			}
		})
		r, err := Check(t.Context(), f.env.meta, f.env.objs, CheckOptions{FSID: f.env.opts.FSID, MaxProblems: 7})
		if err != nil || len(r.Problems) != 7 {
			t.Errorf("%d problems, %v, want 7", len(r.Problems), err)
		}
	})

	t.Run("not a file system", func(t *testing.T) {
		if _, err := Check(t.Context(), newEnvUnformatted(t), nil, CheckOptions{FSID: "x"}); err != ErrNotFormatted {
			t.Errorf("Check = %v, want ErrNotFormatted", err)
		}
	})
}

func rewriteObject(t *testing.T, objs objstore.Store, key string, fn func([]byte) []byte) {
	t.Helper()
	rc, _, err := objs.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := objs.Put(t.Context(), key, bytes.NewReader(fn(data)), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
}
