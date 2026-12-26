package nfs4

// RPC program of NFS.
const (
	Program = 100003
	Version = 4

	procNull     = 0
	procCompound = 1
)

// Operations of NFSv4.1 (RFC 8881, section 18).
const (
	opAccess            = 3
	opClose             = 4
	opCommit            = 5
	opCreate            = 6
	opGetattr           = 9
	opGetfh             = 10
	opLink              = 11
	opLock              = 12
	opLockt             = 13
	opLocku             = 14
	opLookup            = 15
	opLookupp           = 16
	opOpen              = 18
	opOpenattr          = 19
	opNverify           = 17
	opOpenDowngrade     = 21
	opPutfh             = 22
	opPutpubfh          = 23
	opPutrootfh         = 24
	opRead              = 25
	opReaddir           = 26
	opReadlink          = 27
	opRemove            = 28
	opRename            = 29
	opRestorefh         = 31
	opSavefh            = 32
	opSecinfo           = 33
	opSetattr           = 34
	opVerify            = 37
	opWrite             = 38
	opBindConnToSession = 41
	opExchangeID        = 42
	opCreateSession     = 43
	opDestroySession    = 44
	opFreeStateid       = 45
	opSecinfoNoName     = 52
	opSequence          = 53
	opTestStateid       = 55
	opDestroyClientid   = 57
	opReclaimComplete   = 58

	opFirst   = 3
	opLast    = 58
	opIllegal = 10044
)

// Operations of NFSv4.2 (RFC 7862, section 15). The numbers up to
// opLast42 are operations of that minor version, also those that are not
// implemented: the extended attributes of RFC 8276 end at 75.
const (
	opAllocate    = 59
	opCopy        = 60
	opDeallocate  = 62
	opReadPlus    = 68
	opClone       = 71
	opGetxattr    = 72
	opSetxattr    = 73
	opListxattrs  = 74
	opRemovexattr = 75
	opSeek        = 69

	opLast42 = 75
)

// data_content4, what SEEK looks for and what READ_PLUS returns.
const (
	contentData = 0
	contentHole = 1
)

var opNames = map[uint32]string{
	opAccess: "ACCESS", opClose: "CLOSE", opCommit: "COMMIT", opCreate: "CREATE",
	opGetattr: "GETATTR", opGetfh: "GETFH", opLink: "LINK", opLookup: "LOOKUP",
	opLookupp: "LOOKUPP", opOpen: "OPEN", opOpenattr: "OPENATTR", opOpenDowngrade: "OPEN_DOWNGRADE",
	opPutfh: "PUTFH", opPutpubfh: "PUTPUBFH", opPutrootfh: "PUTROOTFH", opRead: "READ",
	opReaddir: "READDIR", opReadlink: "READLINK", opRemove: "REMOVE", opRename: "RENAME",
	opRestorefh: "RESTOREFH", opSavefh: "SAVEFH", opSecinfo: "SECINFO", opSetattr: "SETATTR",
	opWrite: "WRITE", opBindConnToSession: "BIND_CONN_TO_SESSION", opExchangeID: "EXCHANGE_ID",
	opCreateSession: "CREATE_SESSION", opDestroySession: "DESTROY_SESSION",
	opSecinfoNoName: "SECINFO_NO_NAME", opSequence: "SEQUENCE",
	opDestroyClientid: "DESTROY_CLIENTID", opReclaimComplete: "RECLAIM_COMPLETE",
	opNverify: "NVERIFY", opVerify: "VERIFY", opFreeStateid: "FREE_STATEID", opTestStateid: "TEST_STATEID",
	opLock: "LOCK", opLockt: "LOCKT", opLocku: "LOCKU",
	opCopy: "COPY", opClone: "CLONE", opGetxattr: "GETXATTR", opSetxattr: "SETXATTR", opListxattrs: "LISTXATTRS", opRemovexattr: "REMOVEXATTR", opAllocate: "ALLOCATE", opDeallocate: "DEALLOCATE", opReadPlus: "READ_PLUS", opSeek: "SEEK",
	opIllegal: "ILLEGAL",
}

// Status codes (nfsstat4).
const (
	OK                      uint32 = 0
	ErrPerm                 uint32 = 1
	ErrNoent                uint32 = 2
	ErrIO                   uint32 = 5
	ErrNxio                 uint32 = 6
	ErrAccess               uint32 = 13
	ErrExist                uint32 = 17
	ErrXdev                 uint32 = 18
	ErrRofs                 uint32 = 30
	ErrNotdir               uint32 = 20
	ErrIsdir                uint32 = 21
	ErrInval                uint32 = 22
	ErrFbig                 uint32 = 27
	ErrNospc                uint32 = 28
	ErrDquot                uint32 = 69
	ErrMlink                uint32 = 31
	ErrNametoolong          uint32 = 63
	ErrNotempty             uint32 = 66
	ErrStale                uint32 = 70
	ErrBadhandle            uint32 = 10001
	ErrBadCookie            uint32 = 10003
	ErrNotsupp              uint32 = 10004
	ErrToosmall             uint32 = 10005
	ErrServerfault          uint32 = 10006
	ErrBadtype              uint32 = 10007
	ErrDelay                uint32 = 10008
	ErrNofilehandle         uint32 = 10020
	ErrMinorVersMismatch    uint32 = 10021
	ErrStaleClientid        uint32 = 10022
	ErrOldStateid           uint32 = 10024
	ErrBadStateid           uint32 = 10025
	ErrNotSame              uint32 = 10027
	ErrSymlink              uint32 = 10029
	ErrRestorefh            uint32 = 10030
	ErrAttrnotsupp          uint32 = 10032
	ErrNoGrace              uint32 = 10033
	ErrBadxdr               uint32 = 10036
	ErrOpenmode             uint32 = 10038
	ErrBadowner             uint32 = 10039
	ErrBadname              uint32 = 10041
	ErrOpIllegal            uint32 = 10044
	ErrBadsession           uint32 = 10052
	ErrBadslot              uint32 = 10053
	ErrSeqMisordered        uint32 = 10063
	ErrSequencePos          uint32 = 10064
	ErrRetryUncachedRep     uint32 = 10068
	ErrTooManyOps           uint32 = 10070
	ErrOpNotInSession       uint32 = 10071
	ErrClientidBusy         uint32 = 10074
	ErrNotOnlyOp            uint32 = 10081
	ErrWrongType            uint32 = 10083
	ErrEncrAlgUnsupp        uint32 = 10079
	ErrConnNotBoundToSesson uint32 = 10055
	ErrSame                 uint32 = 10009
	ErrDenied               uint32 = 10010
	ErrLocked               uint32 = 10012
	ErrGrace                uint32 = 10013
	ErrShareDenied          uint32 = 10015
	ErrClidInuse            uint32 = 10017
	ErrLocksHeld            uint32 = 10037
	ErrCompleteAlready      uint32 = 10054
	ErrUnionNotsupp         uint32 = 10090
	ErrNoxattr              uint32 = 10095
	ErrXattr2big            uint32 = 10096
	ErrReqTooBig            uint32 = 10065
	ErrRepTooBig            uint32 = 10066
	ErrRepTooBigToCache     uint32 = 10067
)

// File types (nfs_ftype4).
const (
	nf4Reg  = 1
	nf4Dir  = 2
	nf4Blk  = 3
	nf4Chr  = 4
	nf4Lnk  = 5
	nf4Sock = 6
	nf4Fifo = 7
	// A directory of named attributes, and a named attribute.
	nf4Attrdir   = 8
	nf4Namedattr = 9
)

// Attribute numbers (RFC 8881, section 5).
const (
	attrSupportedAttrs    = 0
	attrType              = 1
	attrFHExpireType      = 2
	attrChange            = 3
	attrSize              = 4
	attrLinkSupport       = 5
	attrSymlinkSupport    = 6
	attrNamedAttr         = 7
	attrFSID              = 8
	attrUniqueHandles     = 9
	attrLeaseTime         = 10
	attrRdattrError       = 11
	attrCansettime        = 15
	attrCaseInsensitive   = 16
	attrCasePreserving    = 17
	attrChownRestricted   = 18
	attrFilehandle        = 19
	attrFileid            = 20
	attrFilesAvail        = 21
	attrFilesFree         = 22
	attrFilesTotal        = 23
	attrHomogeneous       = 26
	attrMaxfilesize       = 27
	attrMaxlink           = 28
	attrMaxname           = 29
	attrMaxread           = 30
	attrMaxwrite          = 31
	attrMode              = 33
	attrNoTrunc           = 34
	attrNumlinks          = 35
	attrOwner             = 36
	attrOwnerGroup        = 37
	attrRawdev            = 41
	attrSpaceAvail        = 42
	attrSpaceFree         = 43
	attrSpaceTotal        = 44
	attrSpaceUsed         = 45
	attrTimeAccess        = 47
	attrTimeAccessSet     = 48
	attrTimeDelta         = 51
	attrTimeMetadata      = 52
	attrTimeModify        = 53
	attrTimeModifySet     = 54
	attrMountedOnFileid   = 55
	attrSuppattrExclcreat = 75
	attrXattrSupport      = 82
)

// ACCESS bits.
const (
	access4Read    = 0x01
	access4Lookup  = 0x02
	access4Modify  = 0x04
	access4Extend  = 0x08
	access4Delete  = 0x10
	access4Execute = 0x20
	// Of extended attributes (RFC 8276).
	access4Xaread  = 0x40
	access4Xawrite = 0x80
	access4Xalist  = 0x100
)

// OPEN.
const (
	shareAccessRead  = 1
	shareAccessWrite = 2
	shareAccessBoth  = 3

	lockRead   = 1
	lockWrite  = 2
	lockReadW  = 3
	lockWriteW = 4

	shareDenyNone  = 0
	shareDenyRead  = 1
	shareDenyWrite = 2
	shareDenyBoth  = 3
	// The upper bits of share_access say what delegation the client
	// wants.
	shareAccessWantMask    = 0xff00
	shareAccessWantNoDeleg = 0x0400

	openNoCreate = 0
	openCreate   = 1

	createUnchecked  = 0
	createGuarded    = 1
	createExclusive  = 2
	createExclusive1 = 3

	claimNull         = 0
	claimPrevious     = 1
	claimDelegateCur  = 2
	claimDelegatePrev = 3
	claimFH           = 4
	claimDelegCurFH   = 5
	claimDelegPrevFH  = 6

	openDelegateNone    = 0
	openDelegateNoneExt = 3
	whyNoDelegNotWanted = 0
	whyNoDelegResource  = 2

	openResultLocktypePosix = 4
)

// WRITE.
const (
	unstable4 = 0
	dataSync4 = 1
	fileSync4 = 2
)

// Sessions.
const (
	exchgidFlagUseNonPNFS       = 0x00010000
	exchgidFlagUpdConfirmedRecA = 0x40000000
	exchgidFlagConfirmedR       = 0x80000000

	sp4None   = 0
	rpcsecGSS = 6

	createSessionFlagPersist      = 1
	createSessionFlagConnBackChan = 2
	createSessionFlagConnRDMA     = 4

	cdfc4Fore       = 1
	cdfc4Back       = 2
	cdfc4ForeOrBoth = 3
	cdfc4BackOrBoth = 7
	cdfs4Fore       = 1
	cdfs4Both       = 3
)

// Limits of the items the server decodes.
const (
	maxFHSize    = 128
	maxOpaque    = 1024
	maxNameBytes = 4096 // longer than any valid name, so that those get NAMETOOLONG
	maxPath      = 4096
	maxBitmap    = 8
	verifierSize = 8
	sessionIDLen = 16
	stateOtherSz = 12
)
