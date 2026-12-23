package fusefs

import "github.com/hanwen/go-fuse/v2/fuse"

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
const capabilities = fuse.CAP_WRITEBACK_CACHE | fuse.CAP_HANDLE_KILLPRIV_V2 | fuse.CAP_EXPORT_SUPPORT
