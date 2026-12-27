package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fujiwara/nfs4s3/metastore"
)

// Quotas. A file system that counts keeps, in its metadata, how much each
// subject uses: the file system as a whole, each user and each group that
// owns something. What is counted is what `du` shows: the bytes of regular
// files that extents hold, their sizes less their holes, and the number of
// inodes. The objects in the object store are not counted: not the garbage
// that waits for its collection, and not what a snapshot keeps.
//
// The counts are counters of the metadata store, and a change adds to them
// in the batch that makes it: a count is right whenever the metadata is,
// across a crash too, and nobody has to know it to change it.
//
// The limits come from a Limiter. A change that would take a subject above
// its limit fails, with ErrQuota for a user or a group and ErrNoSpace for
// the file system.

// SubjectKind is what a quota is of.
type SubjectKind byte

const (
	SubjectFS    SubjectKind = 'f' // the file system; the ID is 0
	SubjectUser  SubjectKind = 'u' // what a user owns
	SubjectGroup SubjectKind = 'g' // what a group owns
)

// Subject is who a quota is of.
type Subject struct {
	Kind SubjectKind
	ID   uint32
}

func (s Subject) String() string {
	switch s.Kind {
	case SubjectFS:
		return "the file system"
	case SubjectUser:
		return fmt.Sprintf("user %d", s.ID)
	case SubjectGroup:
		return fmt.Sprintf("group %d", s.ID)
	}
	return fmt.Sprintf("subject %c %d", s.Kind, s.ID)
}

// Name is the subject as commands write it: "fs", "user:1000", "group:50".
func (s Subject) Name() string {
	switch s.Kind {
	case SubjectUser:
		return "user:" + strconv.FormatUint(uint64(s.ID), 10)
	case SubjectGroup:
		return "group:" + strconv.FormatUint(uint64(s.ID), 10)
	}
	return "fs"
}

// ParseSubject reads what Name writes.
func ParseSubject(name string) (Subject, error) {
	if name == "fs" {
		return Subject{Kind: SubjectFS}, nil
	}
	kind, id, _ := strings.Cut(name, ":")
	n, err := strconv.ParseUint(id, 10, 32)
	switch {
	case err != nil:
	case kind == "user":
		return Subject{SubjectUser, uint32(n)}, nil
	case kind == "group":
		return Subject{SubjectGroup, uint32(n)}, nil
	}
	return Subject{}, fmt.Errorf("%w: %q is not the subject of a quota: fs, user:UID or group:GID", ErrInvalid, name)
}

// Limits are what a subject may use. Zero is no limit.
type Limits struct {
	Bytes  uint64
	Inodes uint64
	// Snapshots is how many snapshots the file system may have. It is
	// for SubjectFS only.
	Snapshots uint32

	// How fast the subject may go, in a second: bytes read, bytes
	// written, and operations. They count for who asks and not for who
	// owns the file: the file system, the user and the group of the
	// credentials. One who goes faster waits.
	ReadRate, WriteRate, OpsRate uint64
}

// Usage is what a subject uses.
type Usage struct {
	Bytes  int64
	Inodes int64
}

// Limiter says what the subjects may use. The file system asks on the way
// of every change that makes something larger, for the file system, the
// user and the group: an answer has to be fast.
type Limiter interface {
	Limits(ctx context.Context, s Subject) (Limits, error)
}

// ErrNoQuota is returned where a file system that does not count is asked
// for its quotas. InitQuota makes it count.
var ErrNoQuota = errors.New("vfs: the file system does not count what is used; see InitQuota")

// keyQuota is there in a file system that counts.
var keyQuota = []byte{kindConfig, 'q', 'u', 'o', 't', 'a'}

// The keys of the quotas: kindQuota, what the key holds, and the subject.
const (
	quotaBytes  = 'b' // counter: bytes used
	quotaInodes = 'i' // counter: inodes used
	quotaLimits = 'l' // limits that were set (SetLimits)
)

func quotaKey(what byte, s Subject) []byte {
	return binary.BigEndian.AppendUint32([]byte{kindQuota, what, byte(s.Kind)}, s.ID)
}

func parseQuotaKey(key []byte) (what byte, s Subject, ok bool) {
	if len(key) != 7 || key[0] != kindQuota {
		return 0, s, false
	}
	return key[1], Subject{Kind: SubjectKind(key[2]), ID: binary.BigEndian.Uint32(key[3:])}, true
}

func (l Limits) encode() []byte {
	b := binary.BigEndian.AppendUint64(nil, l.Bytes)
	b = binary.BigEndian.AppendUint64(b, l.Inodes)
	b = binary.BigEndian.AppendUint32(b, l.Snapshots)
	if !l.HasRates() {
		return b
	}
	b = binary.BigEndian.AppendUint64(b, l.ReadRate)
	b = binary.BigEndian.AppendUint64(b, l.WriteRate)
	return binary.BigEndian.AppendUint64(b, l.OpsRate)
}

// decodeLimits reads limits, which have their rates only if they have one.
func decodeLimits(b []byte) (Limits, error) {
	if len(b) != 20 && len(b) != 44 {
		return Limits{}, fmt.Errorf("%w: limits of a quota", ErrCorrupt)
	}
	l := Limits{
		Bytes:     binary.BigEndian.Uint64(b),
		Inodes:    binary.BigEndian.Uint64(b[8:]),
		Snapshots: binary.BigEndian.Uint32(b[16:]),
	}
	if len(b) == 44 {
		l.ReadRate = binary.BigEndian.Uint64(b[20:])
		l.WriteRate = binary.BigEndian.Uint64(b[28:])
		l.OpsRate = binary.BigEndian.Uint64(b[36:])
	}
	return l, nil
}

// charged is what an inode counts for, and for whom, as the metadata has
// it: what was there when the inode was read, and each time it is written.
type charged struct {
	exists   bool
	uid, gid uint32
	bytes    uint64
}

func (n *inode) charge() charged {
	c := charged{exists: true, uid: n.UID, gid: n.GID}
	if n.Type == TypeRegular {
		c.bytes = n.Used
	}
	return c
}

// quota is the state of the quotas of an open file system.
type quota struct {
	// enabled says that the file system counts.
	enabled bool
	limiter Limiter
	// stored are the limits that were set with SetLimits, which are
	// the limiter where the options have none.
	stored *storedLimiter

	// mu is held while a subject is checked against its limit, so that
	// two changes do not both take the last of it.
	mu sync.Mutex
	// reserved is what changes under way and buffered writes are about
	// to add, beyond what the counters say.
	reserved map[Subject]Usage
	// granted are the files that have reserved ahead of their writes,
	// with their owners.
	granted map[*fileBuf][2]uint32
}

// storedLimiter answers with the limits that were set with SetLimits. It
// has them in memory: they are few, they are asked for on the way of every
// write, and only the server that has the file system changes them.
type storedLimiter struct {
	mu     sync.RWMutex
	limits map[Subject]Limits
	// rated is how many subjects have a rate among their limits: with
	// none, an operation has nothing to ask.
	rated atomic.Int64
}

func (l *storedLimiter) Limits(_ context.Context, s Subject) (Limits, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.limits[s], nil
}

func (l *storedLimiter) set(s Subject, limits Limits) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limits[s].HasRates() {
		l.rated.Add(-1)
	}
	if limits.HasRates() {
		l.rated.Add(1)
	}
	if limits == (Limits{}) {
		delete(l.limits, s)
	} else {
		l.limits[s] = limits
	}
}

// openQuota reads whether the file system counts.
func (fs *FS) openQuota(ctx context.Context) error {
	v, err := fs.meta.Get(ctx, keyQuota)
	if err != nil {
		return err
	}
	fs.quota.enabled = v != nil
	fs.quota.reserved = make(map[Subject]Usage)
	fs.quota.granted = make(map[*fileBuf][2]uint32)
	fs.pacer.buckets = make(map[rateKey]*rateBucket)
	if fs.pacer.sleep == nil {
		fs.pacer.sleep = sleepFor
	}
	fs.quota.stored = &storedLimiter{limits: make(map[Subject]Limits)}
	fs.quota.limiter = fs.opts.Limiter
	if fs.quota.limiter == nil {
		fs.quota.limiter = fs.quota.stored
	}
	if !fs.quota.enabled {
		return nil
	}
	qs, err := readQuotas(ctx, fs.meta, fs.scanPageSize)
	if err != nil {
		return err
	}
	for _, q := range qs {
		fs.quota.stored.set(q.Subject, q.Limits)
	}
	return nil
}

// subjectsOf are those that what a user and a group own counts for.
func subjectsOf(uid, gid uint32) [3]Subject {
	return [3]Subject{{Kind: SubjectFS}, {Kind: SubjectUser, ID: uid}, {Kind: SubjectGroup, ID: gid}}
}

// count adds to the batch what the change of an inode does to the counts:
// the inode as it will be stored, or, with gone, its removal. The caller
// commits the batch, or the inode is not used again.
func (fs *FS) count(b *metastore.Batch, n *inode, gone bool) {
	if !fs.quota.enabled {
		return
	}
	old := n.was
	var now charged
	if !gone {
		now = n.charge()
	}
	if old == now {
		return
	}
	add := func(c charged, sign int64) {
		if !c.exists {
			return
		}
		for _, s := range subjectsOf(c.uid, c.gid) {
			if c.bytes != 0 {
				b.Add(quotaKey(quotaBytes, s), sign*int64(c.bytes))
			}
			b.Add(quotaKey(quotaInodes, s), sign)
		}
	}
	switch {
	case old.exists && now.exists && old.uid == now.uid && old.gid == now.gid:
		// The common case: a file grows or shrinks.
		delta := int64(now.bytes) - int64(old.bytes)
		for _, s := range subjectsOf(now.uid, now.gid) {
			b.Add(quotaKey(quotaBytes, s), delta)
		}
	default:
		add(old, -1)
		add(now, 1)
	}
	n.was = now
}

// usage reads what a subject uses.
func usage(ctx context.Context, meta metastore.Store, s Subject) (Usage, error) {
	vs, err := meta.MultiGet(ctx, [][]byte{quotaKey(quotaBytes, s), quotaKey(quotaInodes, s)})
	if err != nil {
		return Usage{}, err
	}
	var u Usage
	if u.Bytes, err = metastore.DecodeCounter(vs[0]); err == nil {
		u.Inodes, err = metastore.DecodeCounter(vs[1])
	}
	if err != nil {
		return Usage{}, fmt.Errorf("%w: usage of %s", ErrCorrupt, s)
	}
	return u, nil
}

// errOver is the error for a subject that is at its limit.
func errOver(s Subject) error {
	if s.Kind == SubjectFS {
		return ErrNoSpace
	}
	return ErrQuota
}

// noLimit is what a subject without a limit of bytes has left.
const noLimit = math.MaxInt64

// over reports whether the subject may not grow by what is asked: its
// limits, what it uses and what is reserved say so. If it may, left is how
// many bytes more it may have after that, or noLimit. The caller holds the
// lock of the quotas.
func (fs *FS) over(ctx context.Context, s Subject, bytes, inodes int64) (full bool, left int64, err error) {
	if bytes <= 0 && inodes <= 0 {
		return false, noLimit, nil
	}
	limits, err := fs.quota.limiter.Limits(ctx, s)
	if err != nil {
		return false, 0, err
	}
	if limits.Bytes == 0 && limits.Inodes == 0 {
		return false, noLimit, nil
	}
	used, err := usage(ctx, fs.meta, s)
	if err != nil {
		return false, 0, err
	}
	r := fs.quota.reserved[s]
	left = noLimit
	if limits.Bytes != 0 && limits.Bytes < noLimit {
		left = int64(limits.Bytes) - max(used.Bytes+r.Bytes, 0) - max(bytes, 0)
		if left < 0 && bytes > 0 {
			return true, 0, nil
		}
		left = max(left, 0)
	}
	if limits.Inodes != 0 && inodes > 0 && uint64(max(used.Inodes+r.Inodes, 0))+uint64(inodes) > limits.Inodes {
		return true, 0, nil
	}
	return false, left, nil
}

// limitedBytes says whether a limit of bytes applies to what a user and a
// group own.
func (fs *FS) limitedBytes(ctx context.Context, uid, gid uint32) (bool, error) {
	for _, s := range subjectsOf(uid, gid) {
		limits, err := fs.quota.limiter.Limits(ctx, s)
		if err != nil {
			return false, storeError(err)
		}
		if limits.Bytes != 0 {
			return true, nil
		}
	}
	return false, nil
}

// storedIn is how many bytes of a range of a file its extents hold.
func (fs *FS) storedIn(ctx context.Context, ino, start, end uint64) (int64, error) {
	extents, err := fs.extentsFrom(ctx, ino, start, end)
	if err != nil {
		return 0, storeError(err)
	}
	var stored int64
	for _, e := range extents {
		if from, to := max(e.Offset, start), min(e.end(), end); to > from {
			stored += int64(to - from)
		}
	}
	return stored, nil
}

// growth is what a subject is about to use more.
type growth struct {
	s             Subject
	bytes, inodes int64
}

// growthOf is what a user and a group that own something use more when it
// grows by so many bytes and inodes.
func growthOf(uid, gid uint32, bytes, inodes int64) []growth {
	subjects := subjectsOf(uid, gid)
	g := make([]growth, len(subjects))
	for i, s := range subjects {
		g[i] = growth{s, bytes, inodes}
	}
	return g
}

// reserve adds to what is reserved, or with a sign of -1 takes it back.
// The caller holds the lock of the quotas.
func (fs *FS) reserve(g []growth, sign int64) {
	for _, g := range g {
		r := fs.quota.reserved[g.s]
		r.Bytes += sign * g.bytes
		r.Inodes += sign * g.inodes
		if r == (Usage{}) {
			delete(fs.quota.reserved, g.s)
		} else {
			fs.quota.reserved[g.s] = r
		}
	}
}

// fits fails when one of the subjects may not grow as it is about to.
// Otherwise it returns how many bytes more they all may have after that,
// or noLimit. The caller holds the lock of the quotas.
func (fs *FS) fits(ctx context.Context, g []growth) (left int64, err error) {
	left = noLimit
	for _, g := range g {
		full, l, err := fs.over(ctx, g.s, g.bytes, g.inodes)
		if err != nil {
			return 0, storeError(err)
		}
		if full {
			return 0, errOver(g.s)
		}
		left = min(left, l)
	}
	return left, nil
}

// mayHold fails when files of these owners may not have so many bytes
// more: more than the file system reports as free, or than their quotas
// leave. It reserves nothing.
func (fs *FS) mayHold(ctx context.Context, uid, gid uint32, bytes uint64) error {
	if bytes > fs.bytesFree() {
		return ErrNoSpace
	}
	if !fs.quota.enabled {
		return nil
	}
	fs.quota.mu.Lock()
	defer fs.quota.mu.Unlock()
	g := growthOf(uid, gid, int64(bytes), 0)
	_, err := fs.fits(ctx, g)
	if err != nil && fs.revokeGrants() {
		_, err = fs.fits(ctx, g)
	}
	return err
}

// take checks that the subjects may grow, and reserves what they grow by
// until the function it returns is called: after the change is committed,
// or given up. What is committed is counted twice for that moment, which
// refuses at most a change that would have just fitted.
func (fs *FS) take(ctx context.Context, g []growth) (release func(), err error) {
	g = slices.DeleteFunc(g, func(g growth) bool { return g.bytes <= 0 && g.inodes <= 0 })
	if !fs.quota.enabled || len(g) == 0 {
		return func() {}, nil
	}
	fs.quota.mu.Lock()
	defer fs.quota.mu.Unlock()
	if _, err := fs.fits(ctx, g); err != nil {
		// What files with buffered writes have reserved ahead and
		// not used may be what is missing.
		if fs.revokeGrants() {
			_, err = fs.fits(ctx, g)
		}
		if err != nil {
			return nil, err
		}
	}
	fs.reserve(g, 1)
	var once sync.Once
	return func() {
		once.Do(func() {
			fs.quota.mu.Lock()
			fs.reserve(g, -1)
			fs.quota.mu.Unlock()
		})
	}, nil
}

// takeFor checks that the inode may be stored as it is now, and reserves
// what that makes its owners use more than they do: the whole of it for an
// inode that is new or has got another owner, and what it has grown by
// otherwise. It is called before the inode is put into its batch.
func (fs *FS) takeFor(ctx context.Context, n *inode) (release func(), err error) {
	if !fs.quota.enabled {
		return func() {}, nil
	}
	old, now := n.was, n.charge()
	grown := int64(now.bytes) - int64(old.bytes)
	g := []growth{{Subject{Kind: SubjectFS}, grown, 0}, {Subject{SubjectUser, now.uid}, grown, 0}, {Subject{SubjectGroup, now.gid}, grown, 0}}
	if !old.exists {
		for i := range g {
			g[i].bytes, g[i].inodes = int64(now.bytes), 1
		}
	} else {
		if old.uid != now.uid {
			g[1].bytes, g[1].inodes = int64(now.bytes), 1
		}
		if old.gid != now.gid {
			g[2].bytes, g[2].inodes = int64(now.bytes), 1
		}
	}
	return fs.take(ctx, g)
}

// grantAhead is the most that a file with buffered writes reserves beyond
// what a write needs, so that the writes after it need not ask: asking
// reads what the owners use, which costs several times what the write
// costs. It reserves no more than a 64th of what the owners have left, so
// that the files that are written together never reserve it all.
const grantAhead = 1 << 20

// reserveWrite reserves, for the owners of a file, the bytes that a write
// that is about to be buffered may add to what the file holds, and fails
// when an owner may not have them. The caller holds the buffer's lock.
func (fs *FS) reserveWrite(ctx context.Context, b *fileBuf, grow int64) error {
	if !fs.quota.enabled || grow <= 0 {
		return nil
	}
	// From what the file has reserved ahead, which others may take back.
	for {
		g := b.grant.Load()
		if g < grow {
			break
		}
		if b.grant.CompareAndSwap(g, g-grow) {
			return nil
		}
	}
	q := &fs.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	have := b.grant.Swap(0)
	delete(q.granted, b)
	need := growthOf(b.uid, b.gid, grow-have, 0)
	left, err := fs.fits(ctx, need)
	if err != nil && fs.revokeGrants() {
		left, err = fs.fits(ctx, need)
	}
	if err != nil {
		fs.reserve(growthOf(b.uid, b.gid, have, 0), -1)
		return err
	}
	var ahead int64
	if left != noLimit {
		ahead = min(grantAhead, left/64)
	}
	fs.reserve(growthOf(b.uid, b.gid, grow-have+ahead, 0), 1)
	if ahead > 0 {
		b.grant.Store(ahead)
		q.granted[b] = [2]uint32{b.uid, b.gid}
	}
	return nil
}

// revokeGrants gives back what the files have reserved ahead, and says
// whether that was anything. The caller holds the lock of the quotas.
func (fs *FS) revokeGrants() bool {
	var any bool
	for b, owners := range fs.quota.granted {
		if g := b.grant.Swap(0); g > 0 {
			fs.reserve(growthOf(owners[0], owners[1], g, 0), -1)
			any = true
		}
		delete(fs.quota.granted, b)
	}
	return any
}

// releaseGrant gives back what a file has reserved ahead: nothing of it
// is buffered any more.
func (fs *FS) releaseGrant(b *fileBuf) {
	if !fs.quota.enabled || b.grant.Load() == 0 {
		return
	}
	q := &fs.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if owners, ok := q.granted[b]; ok {
		fs.reserve(growthOf(owners[0], owners[1], b.grant.Swap(0), 0), -1)
		delete(q.granted, b)
	}
}

// unreserve gives back bytes that were reserved for buffered writes of a
// file of these owners: they are stored and counted, or gone.
func (fs *FS) unreserve(uid, gid uint32, bytes int64) {
	if !fs.quota.enabled || bytes == 0 {
		return
	}
	fs.quota.mu.Lock()
	defer fs.quota.mu.Unlock()
	fs.reserve(growthOf(uid, gid, bytes, 0), -1)
}

// Quota is a subject with what it uses and what it may use.
type Quota struct {
	Subject Subject
	Usage   Usage
	// Limits are those that were set with SetLimits: the file system
	// does not know those of another Limiter.
	Limits Limits
}

// Quotas returns every subject that uses something or has limits that were
// set, the file system first, then the users and the groups by their IDs.
func (fs *FS) Quotas(ctx context.Context) ([]Quota, error) {
	if !fs.quota.enabled {
		return nil, ErrNoQuota
	}
	qs, err := readQuotas(ctx, fs.meta, fs.scanPageSize)
	if err != nil {
		return nil, storeError(err)
	}
	return qs, nil
}

// QuotaOf returns what a subject uses and the limits that were set for it.
func (fs *FS) QuotaOf(ctx context.Context, s Subject) (Quota, error) {
	if !fs.quota.enabled {
		return Quota{}, ErrNoQuota
	}
	q := Quota{Subject: s}
	var err error
	if q.Usage, err = usage(ctx, fs.meta, s); err != nil {
		return q, storeError(err)
	}
	q.Limits, _ = fs.quota.stored.Limits(ctx, s)
	return q, nil
}

func readQuotas(ctx context.Context, meta metastore.Store, page int) ([]Quota, error) {
	bySubject := make(map[Subject]*Quota)
	var start []byte
	for {
		kvs, err := meta.Scan(ctx, []byte{kindQuota}, start, page)
		if err != nil {
			return nil, err
		}
		for _, kv := range kvs {
			what, s, ok := parseQuotaKey(kv.Key)
			if !ok {
				return nil, fmt.Errorf("%w: key of a quota", ErrCorrupt)
			}
			q := bySubject[s]
			if q == nil {
				q = &Quota{Subject: s}
				bySubject[s] = q
			}
			switch what {
			case quotaBytes:
				q.Usage.Bytes, err = metastore.DecodeCounter(kv.Value)
			case quotaInodes:
				q.Usage.Inodes, err = metastore.DecodeCounter(kv.Value)
			case quotaLimits:
				q.Limits, err = decodeLimits(kv.Value)
			default:
				err = metastore.ErrNotCounter
			}
			if err != nil {
				return nil, fmt.Errorf("%w: quota of %s", ErrCorrupt, s)
			}
		}
		if len(kvs) < page {
			break
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}
	qs := make([]Quota, 0, len(bySubject))
	for _, q := range bySubject {
		// A subject that used something once and has no limits.
		if q.Usage == (Usage{}) && q.Limits == (Limits{}) {
			continue
		}
		qs = append(qs, *q)
	}
	slices.SortFunc(qs, func(a, b Quota) int {
		return bytes.Compare(quotaKey(0, a.Subject), quotaKey(0, b.Subject))
	})
	return qs, nil
}

// SetLimits sets the limits of a subject, which the file system then
// answers with where it has no other Limiter. Limits of zero take them
// away. What the subject uses already stays, also above the limits.
func (fs *FS) SetLimits(ctx context.Context, s Subject, l Limits) error {
	if fs.view {
		return ErrReadOnly
	}
	if !fs.quota.enabled {
		return ErrNoQuota
	}
	switch {
	case s.Kind == SubjectFS && s.ID != 0:
		return fmt.Errorf("%w: the file system has no ID", ErrInvalid)
	case s.Kind != SubjectFS && s.Kind != SubjectUser && s.Kind != SubjectGroup:
		return fmt.Errorf("%w: subject of a quota", ErrInvalid)
	case s.Kind != SubjectFS && l.Snapshots != 0:
		return fmt.Errorf("%w: a number of snapshots is for the file system", ErrInvalid)
	}
	var b metastore.Batch
	if l == (Limits{}) {
		b.Delete(quotaKey(quotaLimits, s))
	} else {
		b.Put(quotaKey(quotaLimits, s), l.encode())
	}
	if err := fs.meta.Commit(ctx, &b); err != nil {
		return storeError(err)
	}
	fs.quota.stored.set(s, l)
	fs.pacer.forget(s, l)
	return nil
}

// QuotaStats is what InitQuota found.
type QuotaStats struct {
	Inodes   int64
	Bytes    int64
	Subjects int
}

// countInodes adds up what the inodes of a metadata store count for.
func countInodes(ctx context.Context, meta metastore.Store, page int) (map[Subject]Usage, error) {
	counts := make(map[Subject]Usage)
	var start []byte
	for {
		kvs, err := meta.Scan(ctx, []byte{kindInode}, start, page)
		if err != nil {
			return nil, err
		}
		for _, kv := range kvs {
			if len(kv.Key) != 9 {
				return nil, fmt.Errorf("%w: key of an inode", ErrCorrupt)
			}
			n, err := decodeInode(binary.BigEndian.Uint64(kv.Key[1:]), kv.Value)
			if err != nil {
				return nil, err
			}
			c := n.charge()
			for _, s := range subjectsOf(c.uid, c.gid) {
				u := counts[s]
				u.Bytes += int64(c.bytes)
				u.Inodes++
				counts[s] = u
			}
		}
		if len(kvs) < page {
			break
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}
	return counts, nil
}

// InitQuota makes a file system count what is used: it counts what the
// inodes hold now, and marks the file system as one that counts. No server
// may have the file system meanwhile: the caller has opened the store as
// its writer. On a file system that counts already it counts again, which
// puts right counts that are wrong; the limits that were set stay.
func InitQuota(ctx context.Context, meta metastore.Store) (QuotaStats, error) {
	var stats QuotaStats
	if err := checkRestored(ctx, meta); err != nil {
		return stats, err
	}
	if v, err := meta.Get(ctx, keyFormat); err != nil {
		return stats, err
	} else if v == nil {
		return stats, ErrNotFormatted
	}
	if v, err := meta.Get(ctx, keyView); err != nil {
		return stats, err
	} else if v != nil {
		return stats, ErrReadOnly
	}
	counts, err := countInodes(ctx, meta, scanPageSize)
	if err != nil {
		return stats, err
	}
	var b metastore.Batch
	// The counters that are there, of subjects that may own nothing now.
	var start []byte
	for {
		kvs, err := meta.Scan(ctx, []byte{kindQuota}, start, scanPageSize)
		if err != nil {
			return stats, err
		}
		for _, kv := range kvs {
			if what, _, ok := parseQuotaKey(kv.Key); ok && what != quotaLimits {
				b.Delete(kv.Key)
			}
		}
		if len(kvs) < scanPageSize {
			break
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}
	for s, u := range counts {
		b.Put(quotaKey(quotaBytes, s), metastore.EncodeCounter(u.Bytes))
		b.Put(quotaKey(quotaInodes, s), metastore.EncodeCounter(u.Inodes))
	}
	b.Put(keyQuota, []byte{1})
	if err := meta.Commit(ctx, &b); err != nil {
		return stats, err
	}
	total := counts[Subject{Kind: SubjectFS}]
	stats.Inodes, stats.Bytes, stats.Subjects = total.Inodes, total.Bytes, len(counts)
	return stats, nil
}
