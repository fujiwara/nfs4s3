package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// This file runs scripted scenarios with a crash, or a failure of the
// object store, at every point where one can happen.
//
// A scenario is a list of steps. One run of it counts the requests that
// change the stores: uploads and deletions of objects, and commits of
// metadata. Then the scenario runs again for every such request, with the
// server dying right before the request, and again with the server dying
// right after it took effect. After each death a new instance opens the
// file system, and what it finds must be one of the states the steps
// promise. A failure names its point, and the point can be run alone:
//
//	NFS4S3_EXPLORE_POINT="crash after request 3" go test -run TestExplore/file -v ./vfs/

// mfile is a file of the model.
type mfile struct {
	visible []byte // what reads return
	durable []byte // what a crash leaves
}

// model is what a scenario expects the file system to hold.
type model struct {
	files map[string]*mfile // by path; hard links share the file
	dirs  map[string]bool
}

func newModel() *model {
	return &model{files: make(map[string]*mfile), dirs: make(map[string]bool)}
}

// state lists the paths of the model with their content, as dump lists
// those of a file system.
func (m *model) state(durable bool) map[string]string {
	s := make(map[string]string)
	for p := range m.dirs {
		s[p] = "dir"
	}
	for p, f := range m.files {
		if durable {
			s[p] = "file:" + string(f.durable)
		} else {
			s[p] = "file:" + string(f.visible)
		}
	}
	return s
}

func resize(b []byte, size int) []byte {
	if size <= len(b) {
		return b[:size:size]
	}
	return append(slices.Clone(b), make([]byte, size-len(b))...)
}

func writeAt(b []byte, off int, data []byte) []byte {
	b = resize(b, max(len(b), off+len(data)))
	b = slices.Clone(b)
	copy(b[off:], data)
	return b
}

// step is one operation of a scenario.
type step struct {
	name string
	// run performs the operation.
	run func(x *exploreRun) error
	// begin is what the operation does to the model as soon as it
	// starts, whether it succeeds or not.
	begin func(m *model)
	// apply is what the operation does to the model when it takes
	// effect. An operation that was cut short may or may not have.
	apply func(m *model)
}

// exploreRun is one run of a scenario.
type exploreRun struct {
	t    *testing.T
	env  *testEnv
	live *model
	held map[string]uint64 // inodes held open, by the path they had
	// snaps is what the file system held when each snapshot was made.
	snaps map[segment.ID]map[string]string
}

// parent returns the inode of the directory of a path, and the name in it.
func (x *exploreRun) parent(p string) (uint64, string, error) {
	dir := uint64(RootIno)
	if d := path.Dir(p); d != "." {
		for name := range strings.SplitSeq(d, "/") {
			a, err := x.env.fs.Lookup(x.t.Context(), root, dir, name)
			if err != nil {
				return 0, "", err
			}
			dir = a.Ino
		}
	}
	return dir, path.Base(p), nil
}

func (x *exploreRun) ino(p string) (uint64, error) {
	dir, name, err := x.parent(p)
	if err != nil {
		return 0, err
	}
	a, err := x.env.fs.Lookup(x.t.Context(), root, dir, name)
	return a.Ino, err
}

func sCreate(p string) step {
	return step{
		name: "create " + p,
		run: func(x *exploreRun) error {
			dir, name, err := x.parent(p)
			if err != nil {
				return err
			}
			_, _, _, err = x.env.fs.Create(x.t.Context(), alice, dir, name, 0o644, true)
			return err
		},
		apply: func(m *model) { m.files[p] = &mfile{} },
	}
}

func sMkdir(p string) step {
	return step{
		name: "mkdir " + p,
		run: func(x *exploreRun) error {
			dir, name, err := x.parent(p)
			if err != nil {
				return err
			}
			_, _, err = x.env.fs.Mkdir(x.t.Context(), alice, dir, name, 0o755)
			return err
		},
		apply: func(m *model) { m.dirs[p] = true },
	}
}

// sWrite is a write that is only buffered, or with sync one that is
// persisted before it returns.
func sWrite(p string, off int, data []byte, sync bool) step {
	s := step{
		name: fmt.Sprintf("write %s %d+%d sync=%v", p, off, len(data), sync),
		run: func(x *exploreRun) error {
			ino, err := x.ino(p)
			if err != nil {
				return err
			}
			return x.env.fs.Write(x.t.Context(), alice, ino, uint64(off), data, sync)
		},
		// Even a synchronous write that fails leaves its data in the
		// buffer.
		begin: func(m *model) { m.files[p].visible = writeAt(m.files[p].visible, off, data) },
	}
	if sync {
		s.apply = func(m *model) { m.files[p].durable = m.files[p].visible }
	}
	return s
}

func sCommit(p string) step {
	return step{
		name: "commit " + p,
		run: func(x *exploreRun) error {
			ino, err := x.ino(p)
			if err != nil {
				return err
			}
			return x.env.fs.Commit(x.t.Context(), Cred{}, ino)
		},
		apply: func(m *model) { m.files[p].durable = m.files[p].visible },
	}
}

// sGC runs the garbage collection without the waits that protect what it
// cannot see, of which a scenario has none. It changes nothing a client can
// see.
func sGC() step {
	return step{
		name: "gc",
		run: func(x *exploreRun) error {
			_, err := x.env.fs.GC(x.t.Context(), GCOptions{RepackThreshold: 0.9})
			return err
		},
	}
}

// sSnapshot makes a snapshot, which has what a client can see: the server
// persists what it has buffered first. It changes nothing a client can see.
func sSnapshot() step {
	return step{
		name: "snapshot",
		run: func(x *exploreRun) error {
			snap, err := x.env.fs.CreateSnapshot(x.t.Context(), "")
			if err == nil {
				x.snaps[snap.ID] = x.live.state(false)
			}
			return err
		},
		// What was buffered is persisted, whether the snapshot is made
		// or not.
		apply: func(m *model) {
			for _, f := range m.files {
				f.durable = f.visible
			}
		},
	}
}

// sDeleteSnapshot deletes the oldest snapshot.
func sDeleteSnapshot() step {
	return step{
		name: "delete snapshot",
		run: func(x *exploreRun) error {
			snaps, err := x.env.fs.Snapshots(x.t.Context())
			if err != nil || len(snaps) == 0 {
				return err
			}
			return x.env.fs.DeleteSnapshot(x.t.Context(), snaps[0].ID)
		},
	}
}

func sTruncate(p string, size int) step {
	return step{
		name: fmt.Sprintf("truncate %s %d", p, size),
		run: func(x *exploreRun) error {
			ino, err := x.ino(p)
			if err != nil {
				return err
			}
			sz := uint64(size)
			_, err = x.env.fs.SetAttr(x.t.Context(), alice, ino, SetAttr{Size: &sz})
			return err
		},
		// The size is persisted at once, the buffered writes below it
		// are not.
		apply: func(m *model) {
			f := m.files[p]
			f.visible, f.durable = resize(f.visible, size), resize(f.durable, size)
		},
	}
}

func sRemove(p string) step {
	return step{
		name: "remove " + p,
		run: func(x *exploreRun) error {
			dir, name, err := x.parent(p)
			if err != nil {
				return err
			}
			_, err = x.env.fs.Remove(x.t.Context(), alice, dir, name)
			return err
		},
		apply: func(m *model) {
			delete(m.files, p)
			delete(m.dirs, p)
		},
	}
}

func sRename(from, to string) step {
	return step{
		name: fmt.Sprintf("rename %s %s", from, to),
		run: func(x *exploreRun) error {
			srcDir, srcName, err := x.parent(from)
			if err != nil {
				return err
			}
			dstDir, dstName, err := x.parent(to)
			if err != nil {
				return err
			}
			_, _, err = x.env.fs.Rename(x.t.Context(), alice, srcDir, srcName, dstDir, dstName)
			return err
		},
		apply: func(m *model) {
			if f, ok := m.files[from]; ok {
				delete(m.files, from)
				delete(m.dirs, to)
				m.files[to] = f
				return
			}
			// A directory takes what is below it along.
			moved := func(p string) (string, bool) {
				if p == from {
					return to, true
				}
				if rest, ok := strings.CutPrefix(p, from+"/"); ok {
					return to + "/" + rest, true
				}
				return "", false
			}
			for _, p := range slices.Collect(maps.Keys(m.dirs)) {
				if q, ok := moved(p); ok {
					delete(m.dirs, p)
					m.dirs[q] = true
				}
			}
			for p, f := range maps.Clone(m.files) {
				if q, ok := moved(p); ok {
					delete(m.files, p)
					m.files[q] = f
				}
			}
		},
	}
}

func sLink(from, to string) step {
	return step{
		name: fmt.Sprintf("link %s %s", from, to),
		run: func(x *exploreRun) error {
			ino, err := x.ino(from)
			if err != nil {
				return err
			}
			dir, name, err := x.parent(to)
			if err != nil {
				return err
			}
			_, err = x.env.fs.Link(x.t.Context(), alice, ino, dir, name)
			return err
		},
		apply: func(m *model) { m.files[to] = m.files[from] },
	}
}

// sRead reads a file and compares it with the model.
func sRead(p string) step {
	return step{
		name: "read " + p,
		run: func(x *exploreRun) error {
			ino, err := x.ino(p)
			if err != nil {
				return err
			}
			var got []byte
			for {
				data, eof, err := x.env.fs.Read(x.t.Context(), alice, ino, uint64(len(got)), 3000)
				if err != nil {
					return err
				}
				got = append(got, data...)
				if eof {
					break
				}
			}
			if want := x.live.files[p].visible; !bytes.Equal(got, want) {
				x.t.Errorf("read %s: %d bytes that differ from the %d written", p, len(got), len(want))
			}
			return nil
		},
	}
}

// sHold opens a file, so that removing it keeps its inode.
func sHold(p string) step {
	return step{
		name: "hold " + p,
		run: func(x *exploreRun) error {
			ino, err := x.ino(p)
			if err != nil {
				return err
			}
			x.held[p] = ino
			return x.env.fs.Hold(x.t.Context(), ino)
		},
	}
}

func sRelease(p string) step {
	return step{
		name: "release " + p,
		run:  func(x *exploreRun) error { return x.env.fs.Release(x.t.Context(), x.held[p]) },
	}
}

// scenario is a list of groups of steps. The steps of a group run at the
// same time and must not depend on each other; most groups hold one step.
type scenario struct {
	name   string
	opts   func(*Options)
	groups [][]step
}

func seq(steps ...step) [][]step {
	groups := make([][]step, len(steps))
	for i, s := range steps {
		groups[i] = []step{s}
	}
	return groups
}

func (sc *scenario) steps() []step {
	var all []step
	for _, g := range sc.groups {
		all = append(all, g...)
	}
	return all
}

// replay returns the model after the steps that started, of which those in
// applied took effect.
func (sc *scenario) replay(started, applied []bool) *model {
	m := newModel()
	for i, s := range sc.steps() {
		if !started[i] {
			continue
		}
		if s.begin != nil {
			s.begin(m)
		}
		if applied[i] && s.apply != nil {
			s.apply(m)
		}
	}
	return m
}

var errCrashed = errors.New("the server crashed")

// point is where a run of a scenario is disturbed.
type point struct {
	// index counts the requests to the stores, from 0. Negative
	// disturbs nothing.
	index int
	// after lets the request take effect before it fails.
	after bool
	// crash makes every later request fail too, as if the process had
	// died. Otherwise the one request fails and the run goes on.
	crash bool
}

func (p point) String() string {
	when, what := "before", "failure"
	if p.after {
		when = "after"
	}
	if p.crash {
		what = "crash"
	}
	return fmt.Sprintf("%s %s request %d", what, when, p.index)
}

// injector disturbs the requests of one run at its point.
type injector struct {
	point
	mu    sync.Mutex
	count int
	dead  bool
	trace []string
}

// request is called for every request that counts. It returns the error to
// fail it with, and whether the request is to take effect all the same.
func (j *injector) request(desc string, canLoseReply bool) (err error, effect bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.dead {
		return errCrashed, false
	}
	i := j.count
	j.count++
	j.trace = append(j.trace, desc)
	if i != j.index {
		return nil, true
	}
	effect = j.after && canLoseReply
	if j.crash {
		j.dead = true
		return errCrashed, effect
	}
	return errInjected, effect
}

func (j *injector) install(env *testEnv) {
	env.objs.SetHook(func(op objstore.Op, key string) error {
		mutation := op == objstore.OpPut || op == objstore.OpDelete
		if j.crash && !mutation {
			// A read changes nothing, so a crash around it is the
			// crash around the next change. A dead process reads
			// nothing, though.
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.dead {
				return errCrashed
			}
			return nil
		}
		err, effect := j.request(op.String()+" "+key, mutation)
		if err != nil && effect {
			return fmt.Errorf("%w: %w", err, objstore.ErrLostReply)
		}
		return err
	})
	if !j.crash {
		// A commit of metadata does not fail: the store keeps trying
		// until the object store has it.
		return
	}
	env.disk.SetHook(func(b *metastore.Batch) error {
		err, effect := j.request(fmt.Sprintf("commit of %d keys", b.Len()), true)
		if err != nil && effect {
			return fmt.Errorf("%w: %w", err, memstore.ErrLostReply)
		}
		return err
	})
}

// dump lists the paths of the file system with their content.
func (e *testEnv) dump() map[string]string {
	e.t.Helper()
	state := make(map[string]string)
	var walk func(dir uint64, prefix string)
	walk = func(dir uint64, prefix string) {
		var cookie uint64
		for {
			entries, eof, err := e.fs.ReadDir(e.t.Context(), root, dir, cookie, 100)
			if err != nil {
				e.t.Fatalf("ReadDir: %v", err)
			}
			for _, de := range entries {
				cookie = de.Cookie
				p := prefix + de.Name
				switch de.Type {
				case TypeDirectory:
					state[p] = "dir"
					walk(de.Ino, p+"/")
				default:
					state[p] = "file:" + string(e.readAll(root, de.Ino))
				}
			}
			if eof {
				return
			}
		}
	}
	walk(RootIno, "")
	return state
}

// checkNamespace verifies that the inodes and the directory entries agree:
// every entry names an inode, every inode but the root is named, link counts
// are the numbers of names, and no file waits to be deleted.
func (e *testEnv) checkNamespace() {
	e.t.Helper()
	inodes := make(map[uint64]*inode)
	for _, kv := range e.scanAll([]byte{kindInode}) {
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		n, err := decodeInode(ino, kv.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		inodes[ino] = n
	}
	names := make(map[uint64]uint32)
	subdirs := make(map[uint64]uint32)
	for _, kv := range e.scanAll([]byte{kindDirent}) {
		parent := binary.BigEndian.Uint64(kv.Key[1:])
		_, name, _ := parseDirentKey(kv.Key)
		d, err := decodeDirent(kv.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		child := inodes[d.Ino]
		switch {
		case inodes[parent] == nil || inodes[parent].Type != TypeDirectory:
			e.t.Errorf("entry %q in inode %d, which is not a directory", name, parent)
		case child == nil:
			e.t.Errorf("entry %q in inode %d names inode %d, which does not exist", name, parent, d.Ino)
		case child.Type != d.Type:
			e.t.Errorf("entry %q says type %d, inode %d has type %d", name, d.Type, d.Ino, child.Type)
		case child.Type == TypeDirectory && child.Parent != parent:
			e.t.Errorf("directory %q (inode %d) is in inode %d, but says its parent is %d", name, d.Ino, parent, child.Parent)
		}
		names[d.Ino]++
		if d.Type == TypeDirectory {
			subdirs[parent]++
		}
	}
	for ino, n := range inodes {
		want := names[ino]
		if n.Type == TypeDirectory {
			want = 2 + subdirs[ino]
			if ino != RootIno && names[ino] != 1 {
				e.t.Errorf("directory inode %d has %d names", ino, names[ino])
			}
		} else if want == 0 {
			e.t.Errorf("inode %d has no name", ino)
		}
		if n.Nlink != want {
			e.t.Errorf("inode %d has link count %d, want %d", ino, n.Nlink, want)
		}
	}
	if marks := e.scanAll([]byte{kindOrphan}); len(marks) != 0 {
		e.t.Errorf("%d files still wait to be deleted", len(marks))
	}
}

// runAt runs a scenario with a disturbance at a point and checks what the
// file system holds afterwards. It returns the requests the run made.
func (sc *scenario) runAt(t *testing.T, pt point) []string {
	t.Helper()
	env := newEnv(t, func(o *Options) {
		// Small limits, so that short files have several extents, in
		// segments and inline. One uploader keeps the order of the
		// requests of one flush the same in every run.
		o.InlineThreshold = 64
		o.SegmentTargetSize = 3000
		o.Uploaders = 1
		if sc.opts != nil {
			sc.opts(o)
		}
	})
	inj := &injector{point: pt}
	inj.install(env)
	x := &exploreRun{t: t, env: env, live: newModel(), held: make(map[string]uint64), snaps: make(map[segment.ID]map[string]string)}

	all := sc.steps()
	started := make([]bool, len(all))
	done := make([]bool, len(all))
	base := 0
groups:
	for _, group := range sc.groups {
		errs := make([]error, len(group))
		var wg sync.WaitGroup
		for i, s := range group {
			started[base+i] = true
			wg.Go(func() { errs[i] = s.run(x) })
		}
		wg.Wait()
		for i, s := range group {
			if s.begin != nil {
				s.begin(x.live)
			}
			switch err := errs[i]; {
			case err == nil:
				done[base+i] = true
				if s.apply != nil {
					s.apply(x.live)
				}
			case pt.crash && errors.Is(err, errCrashed):
			case !pt.crash && errors.Is(err, ErrUnavailable) && errors.Is(err, errInjected):
				// The client is asked to try again; the scenario
				// goes on without.
			default:
				t.Errorf("%s: step %q: %v", pt, s.name, err)
			}
		}
		base += len(group)
		inj.mu.Lock()
		dead := inj.dead
		inj.mu.Unlock()
		if dead {
			break groups
		}
	}
	env.objs.SetHook(nil)
	env.disk.SetHook(nil)

	var want []map[string]string
	if pt.crash {
		// The steps that returned took effect. Those that were cut
		// short may have or not, each on its own.
		var open []int
		for i := range all {
			if started[i] && !done[i] {
				open = append(open, i)
			}
		}
		for subset := range 1 << len(open) {
			applied := slices.Clone(done)
			for bit, i := range open {
				applied[i] = subset&(1<<bit) != 0
			}
			want = append(want, sc.replay(started, applied).state(true))
		}
	} else {
		// Without a crash everything is persisted in the end.
		if err := env.fs.Sync(t.Context()); err != nil {
			t.Errorf("%s: sync at the end: %v", pt, err)
		}
		want = append(want, x.live.state(false))
	}

	env.crash()
	if err := env.fs.ReclaimOrphans(t.Context()); err != nil {
		t.Fatalf("%s: %v", pt, err)
	}
	got := env.dump()
	if !slices.ContainsFunc(want, func(w map[string]string) bool { return maps.Equal(w, got) }) {
		t.Errorf("%s (%s): the file system holds\n%s\nwant\n%s", pt, inj.describe(), describeState(got), describeStates(want))
	}
	if r := env.checkStore(!pt.crash); r.UnfinishedSnapshots != 0 {
		t.Errorf("%s: %d snapshots are left unfinished", pt, r.UnfinishedSnapshots)
	}
	env.checkNamespace()
	// Every snapshot that is there is whole, and has what the file system
	// held when it was made.
	for _, snap := range env.snapshots() {
		restored := &testEnv{t: t, fs: env.restored(snap.ID), objs: env.objs, opts: env.opts}
		if want, ok := x.snaps[snap.ID]; ok {
			if got := restored.dump(); !maps.Equal(got, want) {
				t.Errorf("%s: snapshot %s holds\n%s\nwant\n%s", pt, snap.ID, describeState(got), describeState(want))
			}
		}
	}
	// The file system must still work.
	probe := env.create(alice, RootIno, "probe-after-recovery", 0o644)
	env.write(alice, probe.Ino, 0, pattern(500, 1))
	env.commit(probe.Ino)
	wantContent(t, env.readAll(alice, probe.Ino), pattern(500, 1))
	_ = env.fs.Close(context.Background())
	return inj.trace
}

func (j *injector) describe() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.index < 0 || j.index >= len(j.trace) {
		return "no request disturbed"
	}
	return j.trace[j.index]
}

func describeState(s map[string]string) string {
	var b strings.Builder
	for _, p := range slices.Sorted(maps.Keys(s)) {
		v := s[p]
		if content, ok := strings.CutPrefix(v, "file:"); ok {
			v = fmt.Sprintf("file of %d bytes (hash %08x)", len(content), hashOf(content))
		}
		fmt.Fprintf(&b, "    %s: %s\n", p, v)
	}
	if b.Len() == 0 {
		return "    (nothing)\n"
	}
	return b.String()
}

func describeStates(states []map[string]string) string {
	parts := make([]string, len(states))
	for i, s := range states {
		parts[i] = describeState(s)
	}
	return strings.Join(parts, "  or\n")
}

func hashOf(s string) uint32 {
	var sum uint32
	for _, c := range []byte(s) {
		sum = sum*31 + uint32(c)
	}
	return sum
}

// explorePointEnv names one point to run instead of all of them, in the
// form a failure prints it, such as "crash after request 3".
const explorePointEnv = "NFS4S3_EXPLORE_POINT"

func parsePoint(s string) (point, error) {
	var what, when string
	var pt point
	if _, err := fmt.Sscanf(s, "%s %s request %d", &what, &when, &pt.index); err != nil {
		return pt, fmt.Errorf("%s=%q: want \"crash|failure before|after request N\"", explorePointEnv, s)
	}
	pt.crash, pt.after = what == "crash", when == "after"
	return pt, nil
}

// explore runs the scenario undisturbed, then with a crash and with a
// failure at every request.
func (sc *scenario) explore(t *testing.T) {
	if only := os.Getenv(explorePointEnv); only != "" {
		pt, err := parsePoint(only)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s; the requests of the run:\n  %s", pt, strings.Join(sc.runAt(t, pt), "\n  "))
		return
	}
	requests := len(sc.runAt(t, point{index: -1, crash: true}))
	if requests == 0 {
		t.Fatal("the scenario makes no request")
	}
	for i := range requests {
		for _, after := range []bool{false, true} {
			sc.runAt(t, point{index: i, after: after, crash: true})
		}
	}
	// A failure can hit the reads of the object store too.
	all := len(sc.runAt(t, point{index: -1}))
	for i := range all {
		for _, after := range []bool{false, true} {
			sc.runAt(t, point{index: i, after: after})
		}
	}
	t.Logf("%d steps: a crash before and after each of %d requests, a failure of each of %d", len(sc.steps()), requests, all)
}

var scenarios = []scenario{
	{
		name: "file",
		groups: seq(
			sCreate("f"),
			sWrite("f", 0, pattern(5000, 1), false),
			sCommit("f"),
			sWrite("f", 1000, pattern(2000, 2), false),
			sWrite("f", 4990, pattern(30, 3), true), // inline, over the end
			sRead("f"),
			sTruncate("f", 3500),
			sWrite("f", 6000, pattern(4000, 4), false), // leaves a hole
			sWrite("f", 100, pattern(40, 5), false),
			sCommit("f"),
			sRead("f"),
			sTruncate("f", 12_000),
			sWrite("f", 0, pattern(100, 6), false), // never committed
			sRead("f"),
		),
	},
	{
		name: "names",
		groups: seq(
			sCreate("a"),
			sWrite("a", 0, pattern(4000, 1), true),
			sLink("a", "b"),
			sCreate("c"),
			sWrite("c", 0, pattern(300, 2), true),
			sRename("a", "c"), // replaces c, whose data becomes garbage
			sRead("b"),
			sWrite("b", 2000, pattern(3000, 3), false),
			sRemove("c"),
			sCommit("b"),
			sRemove("b"),
		),
	},
	{
		name: "directories",
		groups: seq(
			sMkdir("d"),
			sCreate("d/a"),
			sWrite("d/a", 0, pattern(1000, 1), true),
			sMkdir("e"),
			sRename("d/a", "e/b"),
			sRename("e", "d/e"),
			sRead("d/e/b"),
			sMkdir("d/e/sub"),
			sRename("d", "top"),
			sRemove("top/e/sub"),
			sRemove("top/e/b"),
			sRemove("top/e"),
			sRemove("top"),
		),
	},
	{
		// The flushes of the three files wait for each other and share
		// a segment.
		name: "shared segment",
		opts: func(o *Options) {
			o.SegmentTargetSize = 1 << 20
			o.GroupCommitWindow = 20 * time.Millisecond
		},
		groups: [][]step{
			{sCreate("a")}, {sCreate("b")}, {sCreate("c")},
			{sWrite("a", 0, pattern(1000, 1), false)},
			{sWrite("b", 0, pattern(2000, 2), false)},
			{sWrite("c", 0, pattern(3000, 3), false)},
			{sCommit("a"), sCommit("b"), sCommit("c")},
			{sWrite("a", 500, pattern(1000, 4), true)},
			{sRemove("b")},
			{sTruncate("c", 1500)},
			{sRead("a")}, {sRead("c")},
		},
	},
	{
		// The GC repacks a segment that three files shared, deletes
		// it, and does both again after more changes.
		name: "garbage collection",
		opts: func(o *Options) {
			o.SegmentTargetSize = 1 << 20
			o.GroupCommitWindow = 5 * time.Millisecond
		},
		groups: [][]step{
			{sCreate("a")}, {sCreate("b")}, {sCreate("c")},
			{sWrite("a", 0, pattern(3000, 1), false)},
			{sWrite("b", 0, pattern(3000, 2), false)},
			{sWrite("c", 0, pattern(2000, 3), false)},
			{sCommit("a"), sCommit("b"), sCommit("c")},
			{sRemove("b")},
			{sWrite("a", 1000, pattern(1000, 4), true)},
			{sGC()}, {sGC()},
			{sWrite("c", 500, pattern(800, 5), true)},
			{sTruncate("a", 1200)},
			{sGC()}, {sGC()},
			{sRead("a")}, {sRead("c")},
		},
	},
	{
		// Snapshots between changes, with the garbage collection: one
		// keeps what the files lose, one is deleted, and its segments
		// go.
		name: "snapshots",
		groups: seq(
			sCreate("a"),
			sWrite("a", 0, pattern(4000, 1), true),
			sCreate("b"),
			sWrite("b", 0, pattern(3500, 2), false), // persisted by the snapshot
			sSnapshot(),
			sRemove("a"),
			sWrite("b", 1000, pattern(1000, 3), true),
			sGC(),
			sSnapshot(),
			sTruncate("b", 500),
			sDeleteSnapshot(),
			sGC(), sGC(),
			sRead("b"),
			sSnapshot(),
		),
	},
	{
		name: "removed while open",
		groups: seq(
			sCreate("f"),
			sWrite("f", 0, pattern(3000, 1), true),
			sCreate("g"),
			sHold("f"),
			sRemove("f"),
			sWrite("g", 0, pattern(100, 2), true),
			sRelease("f"),
		),
	},
}

// TestExplore runs every scenario with a crash and with a failure at every
// request to the stores.
func TestExplore(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, sc.explore)
	}
}
