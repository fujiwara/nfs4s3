package sqlitestore

import (
	"context"
	"database/sql"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// As many readers as a connection serves at a time each have a connection
// to the database, and none of them is closed when the readers are done:
// the next reads would have to open it again, which costs more than a read.
func TestReadConnectionsAreKept(t *testing.T) {
	s := openStore(t, objstore.NewMemory())
	mustCommit(t, s, "k")
	ctx := context.Background()
	const readers = 16
	conns := make([]*sql.Conn, readers)
	for i := range conns {
		c, err := s.rdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
	}
	for _, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.rdb.Stats(); st.MaxIdleClosed != 0 || st.Idle != readers {
		t.Errorf("after %d readers at a time: %d connections idle, %d closed for being idle", readers, st.Idle, st.MaxIdleClosed)
	}
	// And the reads go on.
	if v, err := s.Get(ctx, []byte("k")); err != nil || v == nil {
		t.Errorf("Get = %q, %v", v, err)
	}
}
