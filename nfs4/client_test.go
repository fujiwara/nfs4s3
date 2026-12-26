package nfs4

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

// testServer is an NFS server on a file system in memory.
type testServer struct {
	fs   *vfs.FS
	srv  *Server
	addr string
}

// testStores is the stores of a file system, which outlive the instances
// of the file system and of the server that tests start on them.
type testStores struct {
	// objs holds the data. The metadata store uses the store inside it,
	// so that tests can fail the one without the other.
	objs *objstore.Inject
	meta metastore.Store
}

func newTestStores(t testing.TB) *testStores {
	t.Helper()
	ctx := context.Background()
	objs := objstore.NewInject(objstore.NewMemory())
	meta, err := sqlitestore.Open(ctx, sqlitestore.Options{
		ObjectStore:        objs.Store,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{Mode: 0o1777, Quota: true}); err != nil {
		t.Fatal(err)
	}
	return &testStores{objs: objs, meta: meta}
}

// open opens the file system, as a start of the server does.
func (s *testStores) open(t testing.TB, modify ...func(*vfs.Options)) *vfs.FS {
	t.Helper()
	opts := vfs.Options{FSID: "fs-test", FlushInterval: -1}
	for _, fn := range modify {
		fn(&opts)
	}
	fs, err := vfs.Open(context.Background(), s.meta, s.objs, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close(context.Background()) })
	return fs
}

func newTestFS(t testing.TB) *vfs.FS {
	t.Helper()
	return newTestStores(t).open(t)
}

func startTestServer(t *testing.T, fs *vfs.FS, cfg Config) *testServer {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(fs, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	<-srv.recovered
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(time.Minute):
			t.Error("Serve did not return")
		}
	})
	return &testServer{fs: fs, srv: srv, addr: l.Addr().String()}
}

// endGrace ends the grace period of the server, if it is in one.
func (s *testServer) endGrace() {
	s.srv.state.mu.Lock()
	if s.srv.state.grace {
		s.srv.state.endGrace()
	}
	s.srv.unlockState()
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	return startTestServer(t, newTestFS(t), Config{})
}

// op is one operation of a COMPOUND: how to encode its arguments and how
// to decode its result when it succeeds.
type op struct {
	num  uint32
	args func(e *xdr.Encoder)
	res  func(d *xdr.Decoder)
}

// testClient is an NFSv4.1 client with one session, of which it uses one
// slot.
type testClient struct {
	t        *testing.T
	rpc      *rpc.Client
	clientID uint64
	session  sessionID
	seq      uint32 // of the last request on slot 0
	// cache is the value of sa_cachethis.
	cache bool
	// minor is the minor version of the requests behind a SEQUENCE; 0
	// stands for 1.
	minor uint32
	// lastRequest is the encoded arguments of the last COMPOUND.
	lastRequest []byte
	// tolerant makes a failure of the connection end up in broken, and
	// in the status lostReply, instead of failing the test.
	tolerant bool
	broken   error
}

// lostReply is the status of a COMPOUND whose reply never came.
const lostReply = ^uint32(0)

var (
	alice = rpc.Cred{Flavor: rpc.AuthSys, Machine: "test", UID: 1000, GID: 1000, GIDs: []uint32{1000, 50}}
	bob   = rpc.Cred{Flavor: rpc.AuthSys, Machine: "test", UID: 1001, GID: 1001}
)

// dial connects without creating a session.
func (s *testServer) dial(t *testing.T, cred rpc.Cred) *testClient {
	t.Helper()
	rc, err := rpc.Dial(s.addr, Program, Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rc.Close() })
	rc.Cred = cred
	return &testClient{t: t, rpc: rc, cache: true}
}

// connect connects and creates a session for a new client owner.
func (s *testServer) connect(t *testing.T, cred rpc.Cred) *testClient {
	t.Helper()
	c := s.dial(t, cred)
	c.newSession(t.Name()+"/"+time.Now().String(), verifier{1})
	return c
}

// result is the reply to a COMPOUND.
type result struct {
	status   uint32
	statuses []uint32 // of each operation that ran
	ops      []uint32
	raw      []byte
}

// last returns the status of the last operation that ran.
func (r *result) last() uint32 {
	if len(r.statuses) == 0 {
		return r.status
	}
	return r.statuses[len(r.statuses)-1]
}

// raw sends a COMPOUND as it is given, without SEQUENCE.
func (c *testClient) raw(minor uint32, ops ...op) *result {
	c.t.Helper()
	e := xdr.NewEncoder(nil)
	e.String("tag")
	e.Uint32(minor)
	e.Uint32(uint32(len(ops)))
	for _, o := range ops {
		e.Uint32(o.num)
		if o.args != nil {
			o.args(e)
		}
	}
	c.lastRequest = e.Bytes()
	return c.send(c.lastRequest, ops)
}

func (c *testClient) send(request []byte, ops []op) *result {
	c.t.Helper()
	reply, err := c.rpc.Call(procCompound, request)
	if err != nil && c.tolerant {
		c.broken = err
		return &result{status: lostReply}
	}
	if err != nil {
		c.t.Fatalf("COMPOUND: %v", err)
	}
	d := xdr.NewDecoder(reply)
	r := &result{status: d.Uint32(), raw: reply}
	if tag := d.String(100); tag != "tag" {
		c.t.Fatalf("tag = %q", tag)
	}
	n := int(d.Uint32())
	if n > len(ops) {
		c.t.Fatalf("%d results for %d operations", n, len(ops))
	}
	for i := range n {
		num := d.Uint32()
		st := d.Uint32()
		r.ops = append(r.ops, num)
		r.statuses = append(r.statuses, st)
		if num != ops[i].num && num != opIllegal {
			c.t.Fatalf("result %d is of operation %d, want %d", i, num, ops[i].num)
		}
		switch {
		case st == OK && ops[i].res != nil:
			ops[i].res(d)
		case st != OK && num == opSetattr:
			decodeBitmap(d)
		}
		if st != OK && i != n-1 {
			c.t.Fatalf("operation %d failed with %d, but more results follow", i, st)
		}
	}
	if d.Err() != nil {
		c.t.Fatalf("malformed reply: %x", reply)
	}
	// A denied lock is followed by who holds the lock; see denied.
	if len(d.Remaining()) != 0 && r.status != ErrDenied {
		c.t.Fatalf("%d bytes left in the reply after %d results", len(d.Remaining()), n)
	}
	if n > 0 && r.status != r.statuses[n-1] {
		c.t.Fatalf("status %d of the COMPOUND differs from status %d of its last result", r.status, r.statuses[n-1])
	}
	return r
}

func (c *testClient) sequence(seq, slot uint32) op {
	return op{num: opSequence,
		args: func(e *xdr.Encoder) {
			e.Fixed(c.session[:])
			e.Uint32(seq)
			e.Uint32(slot)
			e.Uint32(0)
			e.Bool(c.cache)
		},
		res: func(d *xdr.Decoder) {
			if id := decodeSessionID(d); id != c.session {
				c.t.Errorf("SEQUENCE returned session %x", id)
			}
			if got := d.Uint32(); got != seq {
				c.t.Errorf("SEQUENCE returned sequence ID %d, want %d", got, seq)
			}
			if got := d.Uint32(); got != slot {
				c.t.Errorf("SEQUENCE returned slot %d, want %d", got, slot)
			}
			d.Uint32()
			d.Uint32()
			d.Uint32()
		},
	}
}

// run sends the operations behind a SEQUENCE.
func (c *testClient) run(ops ...op) *result {
	c.t.Helper()
	c.seq++
	r := c.raw(max(c.minor, 1), append([]op{c.sequence(c.seq, 0)}, ops...)...)
	if c.broken != nil {
		return r
	}
	if len(r.statuses) == 0 || r.statuses[0] != OK {
		c.t.Fatalf("SEQUENCE failed: %+v", r)
	}
	return r
}

// ok sends the operations and fails the test unless all succeed.
func (c *testClient) ok(ops ...op) {
	c.t.Helper()
	if r := c.run(ops...); r.status != OK {
		c.t.Fatalf("operation %d (%s) failed with status %d", len(r.statuses)-1, opNames[r.ops[len(r.ops)-1]], r.status)
	}
}

// fail sends the operations and checks that the last one that runs fails
// with the given status.
func (c *testClient) fail(want uint32, ops ...op) {
	c.t.Helper()
	if r := c.run(ops...); r.status != want {
		c.t.Errorf("status %d from operation %d, want %d", r.status, len(r.statuses)-1, want)
	}
}

func (c *testClient) exchangeID(owner string, v verifier, flags uint32, clientID *uint64, seq, replyFlags *uint32) op {
	return op{num: opExchangeID,
		args: func(e *xdr.Encoder) {
			e.Fixed(v[:])
			e.String(owner)
			e.Uint32(flags)
			e.Uint32(sp4None)
			e.Uint32(1) // implementation ID
			e.String("example.org")
			e.String("test client")
			e.Int64(0)
			e.Uint32(0)
		},
		res: func(d *xdr.Decoder) {
			*clientID = d.Uint64()
			*seq = d.Uint32()
			*replyFlags = d.Uint32()
			if how := d.Uint32(); how != sp4None {
				c.t.Errorf("state protection %d", how)
			}
			d.Uint64()
			if major := d.String(maxOpaque); major == "" {
				c.t.Error("empty server owner")
			}
			d.Opaque(maxOpaque)
			if n := d.Uint32(); n != 0 {
				c.t.Errorf("%d implementation IDs", n)
			}
		},
	}
}

var defaultBack = channelAttrs{maxRequestSize: 4096, maxResponseSize: 4096, maxOperations: 2, maxRequests: 1}

func createSession(clientID uint64, seq uint32, fore channelAttrs, session *sessionID, gotFore *channelAttrs) op {
	return createSessionWith(clientID, seq, createSessionFlagConnBackChan, fore, defaultBack, session, gotFore)
}

func createSessionWith(clientID uint64, seq, flags uint32, fore, back channelAttrs, session *sessionID, gotFore *channelAttrs) op {
	return op{num: opCreateSession,
		args: func(e *xdr.Encoder) {
			e.Uint64(clientID)
			e.Uint32(seq)
			e.Uint32(flags)
			encodeChannelAttrs(e, fore)
			encodeChannelAttrs(e, back)
			e.Uint32(0x40000000)
			e.Uint32(1)
			e.Uint32(rpc.AuthSys)
			e.Uint32(0)
			e.String("test")
			e.Uint32(0)
			e.Uint32(0)
			e.Uint32(0)
		},
		res: func(d *xdr.Decoder) {
			*session = decodeSessionID(d)
			d.Uint32()
			d.Uint32()
			*gotFore = decodeChannelAttrs(d)
			decodeChannelAttrs(d)
		},
	}
}

var defaultFore = channelAttrs{maxRequestSize: 4 << 20, maxResponseSize: 4 << 20, maxResponseSizeCached: 4 << 20, maxOperations: 16, maxRequests: 8}

// newSession registers a client owner and creates a session for it.
func (c *testClient) newSession(owner string, v verifier) {
	c.t.Helper()
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID(owner, v, 0, &c.clientID, &seq, &flags)); r.status != OK {
		c.t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var fore channelAttrs
	if r := c.raw(1, createSession(c.clientID, seq, defaultFore, &c.session, &fore)); r.status != OK {
		c.t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	c.seq = 0
	c.ok(op{num: opReclaimComplete, args: func(e *xdr.Encoder) { e.Bool(false) }})
}

// The operations.

func putrootfh() op { return op{num: opPutrootfh} }
func savefh() op    { return op{num: opSavefh} }
func restorefh() op { return op{num: opRestorefh} }
func lookupp() op   { return op{num: opLookupp} }

func putfh(fh []byte) op {
	return op{num: opPutfh, args: func(e *xdr.Encoder) { e.Opaque(fh) }}
}

func getfh(fh *[]byte) op {
	return op{num: opGetfh, res: func(d *xdr.Decoder) { *fh = d.Opaque(maxFHSize) }}
}

func nameOp(num uint32, name string, res func(d *xdr.Decoder)) op {
	return op{num: num, args: func(e *xdr.Encoder) { e.String(name) }, res: res}
}

func lookup(name string) op { return nameOp(opLookup, name, nil) }

type changeInfo struct {
	atomic        bool
	before, after uint64
}

func decodeChangeInfo(d *xdr.Decoder) changeInfo {
	return changeInfo{d.Bool(), d.Uint64(), d.Uint64()}
}

func remove(name string, ci *changeInfo) op {
	return nameOp(opRemove, name, func(d *xdr.Decoder) {
		got := decodeChangeInfo(d)
		if ci != nil {
			*ci = got
		}
	})
}

func rename(oldName, newName string) op {
	return op{num: opRename,
		args: func(e *xdr.Encoder) { e.String(oldName); e.String(newName) },
		res:  func(d *xdr.Decoder) { decodeChangeInfo(d); decodeChangeInfo(d) },
	}
}

func link(name string) op {
	return nameOp(opLink, name, func(d *xdr.Decoder) { decodeChangeInfo(d) })
}

// attrs is a decoded fattr4.
type attrs struct {
	present   bitmap
	supported bitmap
	typ       uint32
	change    uint64
	size      uint64
	fsid      [2]uint64
	lease     uint32
	fh        []byte
	fileid    uint64
	maxRead   uint64
	maxWrite  uint64
	mode      uint32
	nlink     uint32
	owner     string
	group     string
	rawdev    [2]uint32
	spaceFree uint64
	// spaceTotal, filesTotal and filesFree are what the quotas change.
	spaceTotal, filesTotal, filesFree uint64
	atime                             time.Time
	ctime                             time.Time
	mtime                             time.Time
	exclAttrs                         bitmap
	namedAttr                         bool
}

func decodeTime(d *xdr.Decoder) time.Time {
	sec, nsec := d.Int64(), d.Uint32()
	return time.Unix(sec, int64(nsec))
}

func decodeAttrs(t testing.TB, d *xdr.Decoder) attrs {
	var a attrs
	a.present = decodeBitmap(d)
	v := xdr.NewDecoder(d.Opaque(1 << 20))
	for n := range len(a.present) * 32 {
		if !a.present.has(n) {
			continue
		}
		switch n {
		case attrSupportedAttrs:
			a.supported = decodeBitmap(v)
		case attrType:
			a.typ = v.Uint32()
		case attrChange:
			a.change = v.Uint64()
		case attrSize:
			a.size = v.Uint64()
		case attrFSID:
			a.fsid = [2]uint64{v.Uint64(), v.Uint64()}
		case attrLeaseTime:
			a.lease = v.Uint32()
		case attrFilehandle:
			a.fh = v.Opaque(maxFHSize)
		case attrFileid:
			a.fileid = v.Uint64()
		case attrMaxread:
			a.maxRead = v.Uint64()
		case attrMaxwrite:
			a.maxWrite = v.Uint64()
		case attrMode:
			a.mode = v.Uint32()
		case attrNumlinks:
			a.nlink = v.Uint32()
		case attrOwner:
			a.owner = v.String(100)
		case attrOwnerGroup:
			a.group = v.String(100)
		case attrRawdev:
			a.rawdev = [2]uint32{v.Uint32(), v.Uint32()}
		case attrSpaceFree:
			a.spaceFree = v.Uint64()
		case attrTimeAccess:
			a.atime = decodeTime(v)
		case attrTimeMetadata:
			a.ctime = decodeTime(v)
		case attrTimeModify:
			a.mtime = decodeTime(v)
		case attrSuppattrExclcreat:
			a.exclAttrs = decodeBitmap(v)
		case attrTimeDelta:
			decodeTime(v)
		case attrFHExpireType, attrRdattrError, attrMaxlink, attrMaxname:
			v.Uint32()
		case attrNamedAttr:
			a.namedAttr = v.Bool()
		case attrLinkSupport, attrSymlinkSupport, attrUniqueHandles, attrCansettime,
			attrCaseInsensitive, attrCasePreserving, attrChownRestricted, attrHomogeneous, attrNoTrunc,
			attrXattrSupport:
			v.Bool()
		case attrSpaceTotal:
			a.spaceTotal = v.Uint64()
		case attrFilesTotal:
			a.filesTotal = v.Uint64()
		case attrFilesFree:
			a.filesFree = v.Uint64()
		case attrFilesAvail, attrMaxfilesize, attrSpaceAvail, attrSpaceUsed, attrMountedOnFileid:
			v.Uint64()
		default:
			t.Fatalf("attribute %d in a reply", n)
		}
	}
	if v.Err() != nil || len(v.Remaining()) != 0 {
		t.Fatalf("malformed attributes: %v, %d bytes left", v.Err(), len(v.Remaining()))
	}
	return a
}

var standardAttrs = newBitmap(attrType, attrChange, attrSize, attrFileid, attrMode, attrNumlinks,
	attrOwner, attrOwnerGroup, attrTimeAccess, attrTimeMetadata, attrTimeModify)

func getattrBits(t testing.TB, request bitmap, a *attrs) op {
	return op{num: opGetattr,
		args: func(e *xdr.Encoder) { encodeBitmap(e, request) },
		res:  func(d *xdr.Decoder) { *a = decodeAttrs(t, d) },
	}
}

func (c *testClient) getattr(a *attrs) op { return getattrBits(c.t, standardAttrs, a) }

// setAttrs describes a fattr4 to send.
type setAttrs struct {
	size  *uint64
	mode  *uint32
	owner string
	group string
	mtime *time.Time
	touch bool
	// raw adds an attribute by number with an encoded value, for
	// attributes that cannot be set.
	rawAttr  int
	rawValue []byte
}

func (s setAttrs) encode(e *xdr.Encoder) {
	var b bitmap
	v := xdr.NewEncoder(nil)
	if s.size != nil {
		b.set(attrSize)
		v.Uint64(*s.size)
	}
	if s.rawValue != nil && s.rawAttr < attrMode {
		b.set(s.rawAttr)
		v.Raw(s.rawValue)
	}
	if s.mode != nil {
		b.set(attrMode)
		v.Uint32(*s.mode)
	}
	if s.owner != "" {
		b.set(attrOwner)
		v.String(s.owner)
	}
	if s.group != "" {
		b.set(attrOwnerGroup)
		v.String(s.group)
	}
	if s.rawValue != nil && s.rawAttr > attrOwnerGroup {
		b.set(s.rawAttr)
		v.Raw(s.rawValue)
	}
	switch {
	case s.mtime != nil:
		b.set(attrTimeModifySet)
		v.Uint32(1)
		v.Int64(s.mtime.Unix())
		v.Uint32(uint32(s.mtime.Nanosecond()))
	case s.touch:
		b.set(attrTimeModifySet)
		v.Uint32(0)
	}
	encodeBitmap(e, b)
	e.Opaque(v.Bytes())
}

func modeAttr(mode uint32) setAttrs { return setAttrs{mode: &mode} }

func setattr(id stateid, s setAttrs) op {
	return op{num: opSetattr,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); s.encode(e) },
		res:  func(d *xdr.Decoder) { decodeBitmap(d) },
	}
}

func create(typ uint32, name, target string, s setAttrs) op {
	return op{num: opCreate,
		args: func(e *xdr.Encoder) {
			e.Uint32(typ)
			switch typ {
			case nf4Lnk:
				e.String(target)
			case nf4Blk, nf4Chr:
				e.Uint32(8)
				e.Uint32(1)
			}
			e.String(name)
			s.encode(e)
		},
		res: func(d *xdr.Decoder) { decodeChangeInfo(d); decodeBitmap(d) },
	}
}

func mkdir(name string, mode uint32) op { return create(nf4Dir, name, "", modeAttr(mode)) }

func access(request uint32, supported, granted *uint32) op {
	return op{num: opAccess,
		args: func(e *xdr.Encoder) { e.Uint32(request) },
		res:  func(d *xdr.Decoder) { *supported = d.Uint32(); *granted = d.Uint32() },
	}
}

type dirEntry struct {
	cookie uint64
	name   string
	attrs  attrs
}

func readdir(t testing.TB, cookie uint64, maxCount uint32, request bitmap, entries *[]dirEntry, eof *bool) op {
	return op{num: opReaddir,
		args: func(e *xdr.Encoder) {
			e.Uint64(cookie)
			e.Fixed(make([]byte, verifierSize))
			e.Uint32(maxCount)
			e.Uint32(maxCount)
			encodeBitmap(e, request)
		},
		res: func(d *xdr.Decoder) {
			start := len(d.Remaining())
			d.Fixed(verifierSize)
			for d.Bool() {
				*entries = append(*entries, dirEntry{d.Uint64(), d.String(255), decodeAttrs(t, d)})
			}
			*eof = d.Bool()
			if size := start - len(d.Remaining()); size > int(maxCount) {
				t.Errorf("READDIR reply of %d bytes with maxcount %d", size, maxCount)
			}
		},
	}
}

func readlink(target *string) op {
	return op{num: opReadlink, res: func(d *xdr.Decoder) { *target = d.String(maxPath) }}
}

// openArgs describes an OPEN.
type openArgs struct {
	access     uint32
	deny       uint32
	owner      string
	create     bool
	createMode uint32
	attrs      setAttrs
	verifier   verifier
	claim      uint32
	name       string
}

type openResult struct {
	stateid    stateid
	cinfo      changeInfo
	rflags     uint32
	attrset    bitmap
	delegation uint32
}

func open(a openArgs, r *openResult) op {
	return op{num: opOpen,
		args: func(e *xdr.Encoder) {
			e.Uint32(0)
			e.Uint32(a.access)
			e.Uint32(a.deny)
			e.Uint64(0)
			owner := a.owner
			if owner == "" {
				owner = "owner"
			}
			e.String(owner)
			if a.create {
				e.Uint32(openCreate)
				e.Uint32(a.createMode)
				switch a.createMode {
				case createUnchecked, createGuarded:
					a.attrs.encode(e)
				case createExclusive:
					e.Fixed(a.verifier[:])
				case createExclusive1:
					e.Fixed(a.verifier[:])
					a.attrs.encode(e)
				}
			} else {
				e.Uint32(openNoCreate)
			}
			e.Uint32(a.claim)
			switch a.claim {
			case claimNull:
				e.String(a.name)
			case claimPrevious:
				e.Uint32(0)
			}
		},
		res: func(d *xdr.Decoder) {
			r.stateid = decodeStateid(d)
			r.cinfo = decodeChangeInfo(d)
			r.rflags = d.Uint32()
			r.attrset = decodeBitmap(d)
			r.delegation = d.Uint32()
			if r.delegation == openDelegateNoneExt {
				if why := d.Uint32(); why == whyNoDelegResource {
					d.Bool()
				}
			}
		},
	}
}

func closeOp(id stateid) op {
	return op{num: opClose,
		args: func(e *xdr.Encoder) { e.Uint32(0); encodeStateid(e, id) },
		res:  func(d *xdr.Decoder) { decodeStateid(d) },
	}
}

func openDowngrade(id stateid, access uint32, got *stateid) op {
	return op{num: opOpenDowngrade,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint32(0); e.Uint32(access); e.Uint32(0) },
		res:  func(d *xdr.Decoder) { *got = decodeStateid(d) },
	}
}

func read(id stateid, offset uint64, count uint32, data *[]byte, eof *bool) op {
	return op{num: opRead,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint64(offset); e.Uint32(count) },
		res:  func(d *xdr.Decoder) { *eof = d.Bool(); *data = d.Opaque(8 << 20) },
	}
}

type writeResult struct {
	count     uint32
	committed uint32
	verifier  verifier
}

func write(id stateid, offset uint64, stable uint32, data []byte, r *writeResult) op {
	return op{num: opWrite,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint64(offset); e.Uint32(stable); e.Opaque(data) },
		res: func(d *xdr.Decoder) {
			r.count = d.Uint32()
			r.committed = d.Uint32()
			r.verifier = decodeVerifier(d)
		},
	}
}

func commit(v *verifier) op {
	return op{num: opCommit,
		args: func(e *xdr.Encoder) { e.Uint64(0); e.Uint32(0) },
		res:  func(d *xdr.Decoder) { *v = decodeVerifier(d) },
	}
}
