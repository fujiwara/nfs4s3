package objstore_test

import (
	"testing"

	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/objstoretest"
)

func TestMemory(t *testing.T) {
	objstoretest.Run(t, objstore.NewMemory())
}
