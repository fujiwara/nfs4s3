package nfs4

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/blockcache"
	"github.com/fujiwara/nfs4s3/vfs"
)

// TestPerfWarmRead measures random reads of 4 KiB of a file that the server
// has in its cache, from 1, 4 and 16 clients at a time, and writes profiles
// of the last. Not a test: it runs with NFS4S3_PERF=dir.
func TestPerfWarmRead(t *testing.T) {
	dir := os.Getenv("NFS4S3_PERF")
	if dir == "" {
		t.Skip("NFS4S3_PERF is not set")
	}
	const size = 64 << 20
	stores := newTestStores(t)
	cache, err := blockcache.New(stores.objs, blockcache.Options{MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	fs := stores.open(t, func(o *vfs.Options) { o.Cache = cache })
	lone, _ := time.ParseDuration(os.Getenv("NFS4S3_PERF_LONE"))
	s := startTestServer(t, fs, Config{LoneCallTimeout: lone})
	s.endGrace()
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	block := pattern(1<<20, 1)
	var w writeResult
	for off := 0; off < size; off += len(block) {
		c.ok(putfh(fh), write(id, uint64(off), unstable4, block, &w))
	}
	var v verifier
	c.ok(putfh(fh), commit(&v))
	// Read it once, so that it is in the cache.
	var data []byte
	var eof bool
	for off := 0; off < size; off += 1 << 20 {
		c.ok(putfh(fh), read(id, uint64(off), 1<<20, &data, &eof))
	}

	if os.Getenv("NFS4S3_PERF_EXTERNAL") != "" {
		// The clients are another process, as they are in real life:
		// the goroutines of the server do not share threads with them.
		for _, n := range []string{"1", "4", "16"} {
			cmd := exec.Command(os.Args[0], "-test.run", "TestPerfReadClient", "-test.v")
			cmd.Env = append(os.Environ(), "NFS4S3_PERF_ADDR="+s.addr, "NFS4S3_PERF_CLIENTS="+n)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			for line := range strings.SplitSeq(string(out), "\n") {
				if strings.HasPrefix(line, "PERF") {
					fmt.Println(line)
				}
			}
		}
		return
	}
	runtime.SetMutexProfileFraction(5)
	runtime.SetBlockProfileRate(10000)
	for _, n := range []int{1, 4, 16} {
		clients := make([]*testClient, n)
		for i := range clients {
			clients[i] = s.connect(t, alice)
		}
		var cpu *os.File
		if n == 16 || n == 1 {
			cpu, _ = os.Create(fmt.Sprintf("%s/cpu-%d.pprof", dir, n))
			_ = pprof.StartCPUProfile(cpu)
		}
		var ops atomic.Int64
		stop := time.Now().Add(5 * time.Second)
		var wg sync.WaitGroup
		for _, cl := range clients {
			wg.Go(func() {
				var data []byte
				var eof bool
				for time.Now().Before(stop) {
					off := uint64(rand.IntN(size/4096)) * 4096
					if r := cl.run(putfh(fh), read(anonymousStateid, off, 4096, &data, &eof)); r.status != OK {
						t.Errorf("read: %d", r.status)
						return
					}
					ops.Add(1)
				}
			})
		}
		wg.Wait()
		if cpu != nil {
			pprof.StopCPUProfile()
			cpu.Close()
		}
		fmt.Printf("PERF clients=%d reads/s=%d ms/read=%.3f\n", n, ops.Load()/5, float64(n)*5000/float64(ops.Load()))
	}
	for _, name := range []string{"mutex", "block"} {
		f, _ := os.Create(dir + "/" + name + ".pprof")
		_ = pprof.Lookup(name).WriteTo(f, 0)
		f.Close()
	}
}

// TestPerfMeta measures what a "git status" and a listing are made of: a
// LOOKUP with a GETATTR of one of 5,000 files, from 1 and 16 clients, and
// the READDIR of the directory with attributes.
func TestPerfMeta(t *testing.T) {
	dir := os.Getenv("NFS4S3_PERF")
	if dir == "" {
		t.Skip("NFS4S3_PERF is not set")
	}
	const files = 5000
	stores := newTestStores(t)
	fs := stores.open(t, func(o *vfs.Options) { o.Async = vfs.AsyncAll })
	s := startTestServer(t, fs, Config{})
	s.endGrace()
	c := s.connect(t, alice)
	var dfh []byte
	c.ok(putrootfh(), mkdir("d", 0o777), getfh(&dfh))
	for i := range files {
		var res openResult
		var fh []byte
		c.ok(putfh(dfh), open(openArgs{access: shareAccessBoth, create: true, createMode: createUnchecked, name: fmt.Sprintf("f%05d", i), attrs: modeAttr(0o644)}, &res), getfh(&fh))
		if size := os.Getenv("NFS4S3_PERF_SIZE"); size != "" {
			n, _ := strconv.Atoi(size)
			var w writeResult
			c.ok(putfh(fh), write(res.stateid, 0, unstable4, pattern(n, 1), &w))
		}
		c.ok(putfh(fh), closeOp(res.stateid))
	}
	for _, n := range []int{1, 16} {
		clients := make([]*testClient, n)
		for i := range clients {
			clients[i] = s.connect(t, alice)
		}
		var cpu *os.File
		if n == 1 {
			cpu, _ = os.Create(dir + "/meta-cpu.pprof")
			_ = pprof.StartCPUProfile(cpu)
		}
		var ops atomic.Int64
		stop := time.Now().Add(5 * time.Second)
		var wg sync.WaitGroup
		for _, cl := range clients {
			wg.Go(func() {
				var a attrs
				for time.Now().Before(stop) {
					name := fmt.Sprintf("f%05d", rand.IntN(files))
					if r := cl.run(putfh(dfh), lookup(name), cl.getattr(&a)); r.status != OK {
						t.Errorf("lookup: %d", r.status)
						return
					}
					ops.Add(1)
				}
			})
		}
		wg.Wait()
		if cpu != nil {
			pprof.StopCPUProfile()
			cpu.Close()
		}
		fmt.Printf("PERF stat clients=%d /s=%d ms=%.3f\n", n, ops.Load()/5, float64(n)*5000/float64(ops.Load()))
	}
	cpu, _ := os.Create(dir + "/readdir-cpu.pprof")
	_ = pprof.StartCPUProfile(cpu)
	start := time.Now()
	const rounds = 20
	total := 0
	for range rounds {
		var cookie uint64
		for {
			var entries []dirEntry
			var eof bool
			c.ok(putfh(dfh), readdir(t, cookie, 32<<10, standardAttrs, &entries, &eof))
			total += len(entries)
			if eof {
				break
			}
			cookie = entries[len(entries)-1].cookie
		}
	}
	pprof.StopCPUProfile()
	cpu.Close()
	el := time.Since(start)
	fmt.Printf("PERF readdir entries=%d ms/listing=%.1f us/entry=%.1f\n", total/rounds, float64(el.Milliseconds())/rounds, float64(el.Microseconds())/float64(total))
}

// TestPerfReadClient is the clients of TestPerfWarmRead in a process of
// their own.
func TestPerfReadClient(t *testing.T) {
	addr := os.Getenv("NFS4S3_PERF_ADDR")
	if addr == "" {
		t.Skip("NFS4S3_PERF_ADDR is not set")
	}
	const size = 64 << 20
	n, _ := strconv.Atoi(os.Getenv("NFS4S3_PERF_CLIENTS"))
	s := &testServer{addr: addr}
	var fh []byte
	clients := make([]*testClient, n)
	for i := range clients {
		clients[i] = s.connect(t, alice)
		clients[i].newSession(fmt.Sprintf("child-%d-%d-%d", os.Getpid(), i, time.Now().UnixNano()), verifier{2})
	}
	clients[0].ok(putrootfh(), lookup("f"), getfh(&fh))
	var ops atomic.Int64
	stop := time.Now().Add(5 * time.Second)
	var wg sync.WaitGroup
	for _, cl := range clients {
		wg.Go(func() {
			var data []byte
			var eof bool
			for time.Now().Before(stop) {
				off := uint64(rand.IntN(size/4096)) * 4096
				if r := cl.run(putfh(fh), read(anonymousStateid, off, 4096, &data, &eof)); r.status != OK {
					t.Errorf("read: %d", r.status)
					return
				}
				ops.Add(1)
			}
		})
	}
	wg.Wait()
	fmt.Printf("PERF external clients=%d reads/s=%d ms/read=%.3f\n", n, ops.Load()/5, float64(n)*5000/float64(ops.Load()))
}
