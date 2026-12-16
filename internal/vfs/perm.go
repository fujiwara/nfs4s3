package vfs

// permits reports which of the access bits in mask the credentials have on
// an inode, going by its owner, group and mode.
func permits(cred Cred, n *inode, mask uint32) uint32 {
	if cred.isRoot() {
		granted := mask
		// Even root may only execute a file that somebody may execute.
		if n.Type != TypeDirectory && n.Mode&0o111 == 0 {
			granted &^= AccessExecute
		}
		return granted
	}
	var bits uint32
	switch {
	case cred.UID == n.UID:
		bits = n.Mode >> 6
	case cred.inGroup(n.GID):
		bits = n.Mode >> 3
	default:
		bits = n.Mode
	}
	return mask & bits & 7
}

func checkAccess(cred Cred, n *inode, mask uint32) error {
	if permits(cred, n, mask) != mask {
		return ErrAccess
	}
	return nil
}

// checkSticky applies the sticky bit: in a sticky directory, only root, the
// owner of the directory and the owner of the entry may remove or rename it.
func checkSticky(cred Cred, dir, target *inode) error {
	if dir.Mode&ModeSticky == 0 || cred.isRoot() || cred.UID == dir.UID || cred.UID == target.UID {
		return nil
	}
	return ErrPerm
}

func validName(name string) error {
	if name == "" || name == "." || name == ".." {
		return ErrInvalid
	}
	if len(name) > MaxNameLength {
		return ErrNameTooLong
	}
	for i := range len(name) {
		if name[i] == '/' || name[i] == 0 {
			return ErrInvalid
		}
	}
	return nil
}
