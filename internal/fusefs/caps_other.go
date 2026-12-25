//go:build !linux

package fusefs

import "github.com/hanwen/go-fuse/v2/fuse"

const capabilities = fuse.CAP_WRITEBACK_CACHE

// Asynchronous direct I/O is not asked for, so no write is taken for one
// that went past the page cache.
const openDirect = 0
