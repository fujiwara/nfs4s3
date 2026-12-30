package nfs4

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore/s3store"
	"github.com/fujiwara/nfs4s3/vfs"
)

// The crash test needs a server that can be killed, so the test binary runs
// itself as one when these are set.
const (
	crashEndpointEnv = "NFS4S3_CRASH_TEST_ENDPOINT"
	crashBucketEnv   = "NFS4S3_CRASH_TEST_BUCKET"
	crashDirEnv      = "NFS4S3_CRASH_TEST_DIR"
)

func TestMain(m *testing.M) {
	if os.Getenv(crashEndpointEnv) != "" {
		if err := crashServer(); err != nil {
			log.Fatal(err)
		}
		return
	}
	os.Exit(m.Run())
}

// crashServer serves a file system in the bucket until it is killed. It
// writes the address it listens on to a file in its directory.
func crashServer() error {
	ctx := context.Background()
	dir := os.Getenv(crashDirEnv)
	objs, err := s3store.New(ctx, s3store.Config{
		Bucket:       os.Getenv(crashBucketEnv),
		Endpoint:     os.Getenv(crashEndpointEnv),
		UsePathStyle: true,
	})
	if err != nil {
		return err
	}
	meta, err := sqlitestore.Open(ctx, sqlitestore.Options{
		ObjectStore: objs,
		Prefix:      "crash/meta",
		Dir:         filepath.Join(dir, "meta"),
	})
	if err != nil {
		return err
	}
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{Mode: 0o1777, Quota: true}); err != nil && !errors.Is(err, vfs.ErrExist) {
		return err
	}
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{FSID: "crash", FlushInterval: 200 * time.Millisecond})
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addrFile := filepath.Join(dir, "addr")
	if err := os.WriteFile(addrFile+".tmp", []byte(l.Addr().String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(addrFile+".tmp", addrFile); err != nil {
		return err
	}
	// Do not outlive a test that died without killing its server.
	go func() {
		for os.Getppid() != 1 {
			time.Sleep(time.Second)
		}
		os.Exit(1)
	}()
	return NewServer(fs, Config{LeaseTime: time.Second}).Serve(ctx, l)
}

// crashData is the content of a file of the crash test: a function of the
// file and the offset, so that it can be checked without keeping it.
func crashData(seed byte, offset uint64, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		off := offset + uint64(i)
		b[i] = seed + byte(off*7) + byte(off>>8) + byte(off>>16)
	}
	return b
}

// crashFile is what a client was promised about a file.
type crashFile struct {
	name string
	seed byte
	// durable are the ranges whose writes were acknowledged as stable or
	// were committed. The file itself exists in any case: its creation
	// was acknowledged.
	durable [][2]uint64
}

// TestCrashDurability kills the server while clients write, and checks
// after every restart that all that had been acknowledged as durable is
// there: created files, data written with FILE_SYNC, and data covered by a
// COMMIT.
func TestCrashDurability(t *testing.T) {
	if testing.Short() {
		t.Skip("starts servers and kills them")
	}
	s3 := s3test.Start(t)
	dir := t.TempDir()
	start := func() (*testServer, func()) {
		t.Helper()
		addrFile := filepath.Join(dir, "addr")
		_ = os.Remove(addrFile)
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(),
			crashEndpointEnv+"="+s3.Endpoint,
			crashBucketEnv+"="+s3.Bucket,
			crashDirEnv+"="+dir,
		)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()
		var once sync.Once
		kill := func() {
			once.Do(func() { _ = cmd.Process.Kill() })
			<-exited
		}
		t.Cleanup(kill)
		deadline := time.Now().Add(time.Minute)
		for {
			addr, err := os.ReadFile(addrFile)
			if err == nil {
				return &testServer{addr: string(addr)}, kill
			}
			select {
			case <-exited:
				t.Fatal("the server exited while starting")
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("the server did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// connect returns a client whose requests are answered: after a
	// restart the server first waits for the clients of before.
	connect := func(s *testServer, owner string) *testClient {
		t.Helper()
		c := s.dial(t, alice)
		c.newSession(owner, verifier{1})
		deadline := time.Now().Add(30 * time.Second)
		for {
			var a attrs
			r := c.run(putrootfh(), read(anonymousStateid, 0, 1, new([]byte), new(bool)))
			if r.status != ErrGrace {
				c.ok(putrootfh(), c.getattr(&a))
				return c
			}
			if time.Now().After(deadline) {
				t.Fatal("the grace period did not end")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	var (
		mu    sync.Mutex
		files []*crashFile
	)
	verify := func(s *testServer, round int) {
		t.Helper()
		c := connect(s, fmt.Sprint("verifier ", round))
		mu.Lock()
		defer mu.Unlock()
		var bytesChecked uint64
		for _, f := range files {
			var fh []byte
			var a attrs
			if r := c.run(putrootfh(), lookup(f.name), getfh(&fh), c.getattr(&a)); r.status != OK {
				t.Errorf("round %d: %s, whose creation was acknowledged: status %d", round, f.name, r.status)
				continue
			}
			for _, rg := range f.durable {
				if a.size < rg[1] {
					t.Errorf("round %d: %s has %d bytes, but [%d, %d) was acknowledged as durable", round, f.name, a.size, rg[0], rg[1])
					break
				}
				for off := rg[0]; off < rg[1]; {
					n := min(rg[1]-off, 512<<10)
					var got []byte
					var eof bool
					c.ok(putfh(fh), read(anonymousStateid, off, uint32(n), &got, &eof))
					if !bytes.Equal(got, crashData(f.seed, off, int(n))) {
						t.Errorf("round %d: %s differs in [%d, %d) from what was acknowledged as durable", round, f.name, off, off+n)
						break
					}
					off += n
					bytesChecked += n
				}
			}
		}
		t.Logf("round %d: %d files and %d durable bytes are intact", round, len(files), bytesChecked)
	}

	// writer creates files and appends to them until the server is gone.
	writer := func(s *testServer, round, id int, ready func()) {
		// Also when the session fails, which ends this goroutine.
		ready = sync.OnceFunc(ready)
		defer ready()
		c := s.dial(t, alice)
		c.newSession(fmt.Sprint("writer ", round, " ", id), verifier{1})
		c.tolerant = true
		ready()
		r := rand.New(rand.NewPCG(uint64(round), uint64(id)))
		// send repeats a request while the server asks to wait, and
		// reports whether it succeeded.
		send := func(ops ...op) bool {
			for {
				res := c.run(ops...)
				switch {
				case c.broken != nil:
					return false
				case res.status == OK:
					return true
				case res.status == ErrDelay || res.status == ErrGrace:
					time.Sleep(20 * time.Millisecond)
				default:
					t.Errorf("writer %d: status %d", id, res.status)
					return false
				}
			}
		}
		for n := 0; ; n++ {
			f := &crashFile{name: fmt.Sprintf("r%d-w%d-%d", round, id, n), seed: byte(r.Uint32())}
			var res openResult
			var fh []byte
			if !send(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, createMode: createUnchecked, name: f.name, attrs: modeAttr(0o666)}, &res), getfh(&fh)) {
				return
			}
			mu.Lock()
			files = append(files, f)
			mu.Unlock()
			var end uint64
			var verf *verifier
			for range 1 + r.IntN(30) {
				size := 1 + r.IntN(200_000)
				stable := uint32(unstable4)
				if r.IntN(4) == 0 {
					stable = fileSync4
				}
				var w writeResult
				if !send(putfh(fh), write(res.stateid, end, stable, crashData(f.seed, end, size), &w)) {
					return
				}
				if verf != nil && *verf != w.verifier {
					t.Errorf("writer %d: the write verifier changed without a restart", id)
					return
				}
				verf = &w.verifier
				if w.committed == fileSync4 {
					mu.Lock()
					f.durable = append(f.durable, [2]uint64{end, end + uint64(size)})
					mu.Unlock()
				}
				end += uint64(size)
				if r.IntN(5) == 0 {
					var v verifier
					if !send(putfh(fh), commit(&v)) {
						return
					}
					if v != w.verifier {
						t.Errorf("writer %d: the write verifier changed without a restart", id)
						return
					}
					mu.Lock()
					f.durable = [][2]uint64{{0, end}}
					mu.Unlock()
				}
			}
			if !send(putfh(fh), closeOp(res.stateid)) {
				return
			}
		}
	}

	const rounds, writers = 4, 3
	killAfter := rand.New(rand.NewPCG(1, 2))
	for round := range rounds {
		s, kill := start()
		verify(s, round)
		// The server is killed some time after the writers have their
		// sessions: on a slow machine a session takes longer than that
		// time, and a writer without one does not expect the server
		// to go.
		var wg, ready sync.WaitGroup
		ready.Add(writers)
		for id := range writers {
			wg.Go(func() { writer(s, round, id, ready.Done) })
		}
		ready.Wait()
		time.Sleep(500*time.Millisecond + time.Duration(killAfter.IntN(2000))*time.Millisecond)
		kill()
		wg.Wait()
		if t.Failed() {
			return
		}
	}
	s, _ := start()
	verify(s, rounds)
	if len(files) < rounds*writers {
		t.Errorf("only %d files were created", len(files))
	}
}
