package fusefs

import (
	"syscall"

	"github.com/hanwen/go-fuse/v2/fuse"
)

// What is asked of the kernel beyond the defaults of the library.
//
// The write-back cache: the kernel gathers small writes in its page cache
// and sends them together; it writes them out before a file is synced or
// closed.
//
// Clearing the set-ID bits is done here, when the kernel says so with a
// write, a truncation or a change of the owner. Otherwise the kernel asks
// before every write whether the file has capabilities to drop, one
// request for each write.
//
// With export support the kernel can open a file by a handle of it that a
// program kept: it looks up "." of the node, which is the inode.
//
// Asynchronous direct I/O: without it the kernel sends the requests that a
// program submitted together on a file opened with O_DIRECT one after the
// other, each when the one before was answered.
const capabilities = fuse.CAP_WRITEBACK_CACHE | fuse.CAP_HANDLE_KILLPRIV_V2 | fuse.CAP_EXPORT_SUPPORT | fuse.CAP_ASYNC_DIO

// The flag of a write that says that its file is open for direct I/O.
const openDirect = syscall.O_DIRECT
