//go:build !linux

package fusefs

import "github.com/hanwen/go-fuse/v2/fuse"

const capabilities = fuse.CAP_WRITEBACK_CACHE
