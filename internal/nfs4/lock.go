package nfs4

import (
	"encoding/binary"
	"math"
	"slices"
)

// lockRange is a range of bytes of a file, with both ends included: a
// range that reaches to the end of the file, however long it gets, ends at
// the largest offset.
type lockRange struct {
	first, last uint64
	write       bool
}

// newLockRange checks the range of a lock request.
func newLockRange(offset, length uint64, write bool) (lockRange, uint32) {
	switch {
	case length == 0:
		return lockRange{}, ErrInval
	case length == math.MaxUint64:
		// To the end of the file.
		return lockRange{offset, math.MaxUint64, write}, OK
	case length-1 > math.MaxUint64-offset:
		return lockRange{}, ErrInval
	}
	return lockRange{offset, offset + length - 1, write}, OK
}

func (r lockRange) length() uint64 {
	if r.last == math.MaxUint64 {
		return math.MaxUint64
	}
	return r.last - r.first + 1
}

func (r lockRange) overlaps(o lockRange) bool {
	return r.first <= o.last && o.first <= r.last
}

// setRange returns the ranges of one lock-owner after it locks or unlocks
// r, as POSIX has it: the new state replaces whatever the owner held in
// the range, which splits, upgrades or downgrades its locks, and
// neighbours of the same kind become one. The ranges are sorted and do not
// overlap.
func setRange(ranges []lockRange, r lockRange, lock bool) []lockRange {
	out := make([]lockRange, 0, len(ranges)+2)
	for _, e := range ranges {
		if !e.overlaps(r) {
			out = append(out, e)
			continue
		}
		if e.first < r.first {
			out = append(out, lockRange{e.first, r.first - 1, e.write})
		}
		if e.last > r.last {
			out = append(out, lockRange{r.last + 1, e.last, e.write})
		}
	}
	if lock {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b lockRange) int {
		if a.first < b.first {
			return -1
		}
		return 1
	})
	merged := out[:0]
	for _, e := range out {
		if n := len(merged); n > 0 && merged[n-1].write == e.write && merged[n-1].last+1 == e.first {
			merged[n-1].last = e.last
			continue
		}
		merged = append(merged, e)
	}
	return merged
}

// lockState is the locks of one lock-owner on one file.
type lockState struct {
	id     stateid
	client *client
	owner  string
	// open is the open that the lock-owner locked the file through.
	open   *openState
	ranges []lockRange
}

type lockKey struct {
	clientID uint64
	owner    string
	ino      uint64
}

// lockConflict returns a lock of another lock-owner that forbids r.
func (t *stateTable) lockConflict(ino uint64, c *client, owner string, r lockRange) (*lockState, lockRange, bool) {
	for _, l := range t.locksByIno[ino] {
		if l.client == c && l.owner == owner {
			continue
		}
		for _, e := range l.ranges {
			if e.overlaps(r) && (e.write || r.write) {
				return l, e, true
			}
		}
	}
	return nil, lockRange{}, false
}

// newLock creates the lock state of a lock-owner on the file of an open.
func (t *stateTable) newLock(o *openState, owner string) *lockState {
	l := &lockState{client: o.client, owner: owner, open: o}
	binary.BigEndian.PutUint32(l.id.other[:], t.epoch)
	binary.BigEndian.PutUint64(l.id.other[4:], t.next())
	t.locks[l.id.other] = l
	t.locksByKey[lockKey{o.client.id, owner, o.ino}] = l
	t.locksByIno[o.ino] = append(t.locksByIno[o.ino], l)
	o.locks = append(o.locks, l)
	return l
}

func (t *stateTable) removeLock(l *lockState) {
	ino := l.open.ino
	delete(t.locks, l.id.other)
	delete(t.locksByKey, lockKey{l.client.id, l.owner, ino})
	same := func(x *lockState) bool { return x == l }
	if rest := slices.DeleteFunc(t.locksByIno[ino], same); len(rest) == 0 {
		delete(t.locksByIno, ino)
	} else {
		t.locksByIno[ino] = rest
	}
	l.open.locks = slices.DeleteFunc(l.open.locks, same)
}

func (t *stateTable) lookupLock(c *client, id stateid) (*lockState, uint32) {
	l := t.locks[id.other]
	if l == nil || l.client != c {
		return nil, ErrBadStateid
	}
	switch {
	case id.seqid == 0:
		// Stands for the current sequence ID.
	case id.seqid > l.id.seqid:
		return nil, ErrBadStateid
	case id.seqid < l.id.seqid:
		return nil, ErrOldStateid
	}
	return l, OK
}

// holdsLocks reports whether a lock-owner holds a lock through the open.
func (o *openState) holdsLocks() bool {
	for _, l := range o.locks {
		if len(l.ranges) > 0 {
			return true
		}
	}
	return false
}
