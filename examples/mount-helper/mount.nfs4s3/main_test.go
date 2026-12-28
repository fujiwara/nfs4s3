//go:build linux

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	s, path, nfs, err := parse([]string{"server.example.com:/build", "/mnt/b", "-o", "rw,uid=1000,gid=100,groups=7:8,async=all,tlsport=2050,cafile=/etc/ca.pem,noatime"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Hello
	if s.Server != "server.example.com:2050" || s.Dir != "/mnt/b" || path != "/build" || s.CAFile != "/etc/ca.pem" ||
		h.UID == nil || *h.UID != 1000 || h.GID == nil || *h.GID != 100 || !slices.Equal(h.Groups, []uint32{7, 8}) || h.Async != "all" || h.ReadOnly {
		t.Errorf("settings = %+v, path %q", s, path)
	}
	if want := []string{"rw", "noatime", "vers=4.1"}; !slices.Equal(nfs, want) {
		t.Errorf("options for the NFS client = %q, want %q", nfs, want)
	}

	// As mount(8) calls a helper for a line of fstab: flags, and the
	// options that it understands itself among the others.
	s, path, nfs, err = parse([]string{"server:/", "/mnt", "-s", "-o", "ro,async,vers=4.2,_netdev"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Server != "server:2049" || path != "/" || !s.Hello.ReadOnly || s.Hello.Async != "" || s.Hello.UID != nil {
		t.Errorf("settings = %+v, path %q", s, path)
	}
	if want := []string{"ro", "async", "vers=4.2", "_netdev"}; !slices.Equal(nfs, want) {
		t.Errorf("options for the NFS client = %q, want %q", nfs, want)
	}

	for args, want := range map[string]string{
		"server:/ /mnt -o uid=1000":              "go together",
		"server:/ /mnt -o uid=alice,gid=1":       "not an ID",
		"server:/ /mnt -o async=some":            "async=",
		"server:/ /mnt -o port=2049":             "set by the helper",
		"server /mnt":                            "SERVER:/PATH",
		"server:/":                               "usage",
		"server:/ /mnt -o":                       "without options",
		"server:/ /mnt -o groups=1:x,uid=1":      "not an ID",
		"server:/ /mnt -o groups=1":              "groups without",
		"server:/ /mnt /other":                   "unexpected",
		"server:/ /mnt -o uid=1,gid=99999999999": "not an ID",
	} {
		if _, _, _, err := parse(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", args, err, want)
		}
	}
}

func TestMounted(t *testing.T) {
	const table = `25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
98 25 0:52 / /mnt/a rw,relatime shared:60 - nfs4 127.0.0.1:/ rw,vers=4.1,rsize=1048576,port=40001,timeo=600,addr=127.0.0.1
99 25 0:53 / /mnt/with\040space rw,relatime shared:61 - nfs4 127.0.0.1:/sub rw,vers=4.1,port=40001,addr=127.0.0.1
100 25 0:54 / /mnt/other rw,relatime - nfs4 10.0.0.1:/ rw,vers=4.1,port=40002,addr=10.0.0.1
101 25 0:55 / /mnt/disk rw - ext4 127.0.0.1:/ rw,port=40003
`
	for port, want := range map[int]bool{
		40001: true,
		4000:  false, // a port that only begins the same
		40002: false, // of another server
		40003: false, // not NFS
		40004: false,
	} {
		if got := mounted(strings.NewReader(table), port); got != want {
			t.Errorf("mounted(%d) = %v, want %v", port, got, want)
		}
	}
}
