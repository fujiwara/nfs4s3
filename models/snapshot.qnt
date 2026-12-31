/// Snapshots of the file system against the garbage collection, a crash,
/// and the pruning of a copy of the bucket.
///
/// File data is in segments, objects that are written once (gc.qnt).  A
/// snapshot is the metadata of one moment, written to an object (the
/// dump), and a manifest that names the segments the dump refers to.  It
/// copies no segment: while the snapshot is there, the garbage collection
/// must leave them.  The server makes a snapshot in these steps:
///
///   1. it commits a record of the snapshot, as pending;
///   2. it takes a view of the metadata of one moment and writes the dump;
///   3. it commits, as holds, the segments the view refers to;
///   4. it writes the manifest;
///   5. it commits the record as complete.
///
/// A run of the garbage collection reads the extents, and after them the
/// records of the snapshots and their holds (ReadLate).  It deletes
/// nothing while a snapshot is pending (HonourPending), and no segment
/// that is held (HonourHolds).  A server that starts and finds a pending
/// record removes the manifest and then the record: the snapshot was
/// never made.  A snapshot is deleted manifest first, record after.
///
/// The time of the model counts the views (clock).  WithCopy = FALSE
/// leaves the copy out, to keep the model small.
///
/// A change of a file is applied first and in S3 later (Sync); a restart
/// takes back what was not there.  The commits of a snapshot wait for S3,
/// and what was applied before them is there with them.  So the manifest
/// is written after the commit of the holds (HoldFirst): everything that
/// the view saw is then in S3, and a crash cannot bring back a reference
/// that the view did not see.
///
/// Elsewhere a copy of the bucket receives the segments and the manifests
/// some time after they were written, in any order, and no deletion.
/// There a snapshot is complete when its manifest and all its segments
/// have arrived.  Pruning keeps the snapshots from the newest complete one
/// on (m) and deletes the segments that none of them names, of those
/// that were settled before the view of m was taken (Margin): committed,
/// or given up.  A segment that was uploaded before and committed after
/// is named by a later snapshot only.  In nfs4s3 the margin is an age: a
/// segment older than the view of m by the margin of the pruning is taken
/// for settled.
///
/// Not in the model: the order of the reads of the garbage collection
/// against flushes and clones (gc.qnt); a file system that is put back to
/// a snapshot, which refers again to segments that later snapshots do not
/// name; the dump, which is written before the manifest and names what
/// the manifest names.
module snapshot {
  const Files: Set[str]
  const Segments: Set[str]
  /// numbers: a snapshot with a larger one is made later
  const Snaps: Set[int]
  /// of the garbage collection
  const MaxRuns: int
  const MaxRestarts: int
  const MaxPrunes: int
  /// a run deletes nothing while a snapshot is pending
  const HonourPending: bool
  /// a run deletes no segment that is held
  const HonourHolds: bool
  /// a run reads the snapshots after the extents
  const ReadLate: bool
  /// the manifest is written after the commit of the holds
  const HoldFirst: bool
  /// pruning deletes only what was settled before the view
  const Margin: bool
  /// the copy of the bucket is there
  const WithCopy: bool

  /// No segment has this name: a file without data.
  pure val None = ""
  /// A time that is not known yet.
  pure val Never = -1
  /// No snapshot has this number.
  pure val NoSnap = 0

  /// What a manifest names, if the manifest is there.
  type Listing = Absent | Names(Set[str])
  type Metadata = { ref: str -> str, records: Set[str] }
  type Make = { pc: str, snap: int, view: Set[str] }
  type Run = { pc: str, live: Set[str], pending: bool, held: Set[str], dead: Set[str] }

  /// per file, the segment its data is in: metadata, as applied
  var ref: str -> str
  /// the segments that have a record: metadata, as applied
  var records: Set[str]
  /// per snapshot, "none", "pending" or "complete": metadata, in S3 when committed
  var rec: int -> str
  /// per snapshot, the segments it holds: metadata, in S3 when committed
  var holds: int -> Set[str]
  /// ref and records as S3 has them
  var durable: Metadata
  /// the segments whose object exists
  var objects: Set[str]
  /// the segments that were ever uploaded
  var uploaded: Set[str]
  /// per segment, the time when it was committed or given up, or Never
  var settled: str -> int
  /// per snapshot, the segments its manifest names: an object
  var manifest: int -> Listing
  /// per snapshot, the segments of the manifest that was ever written
  var written: int -> Listing
  /// per snapshot, the time when its view was taken, or Never
  var taken: int -> int
  /// the snapshot that is being made: in memory
  var make: Make
  /// the run in progress: in memory
  var gc: Run
  /// how many views were taken: the time of the model
  var clock: int
  /// the segments that have arrived at the copy
  var dsegs: Set[str]
  /// the snapshots whose manifest has arrived at the copy
  var dmanifests: Set[int]
  /// the segments that ever arrived
  var arrived: Set[str]
  /// the segments that pruning deleted at the copy
  var pruned: Set[str]
  /// the time of the view of the snapshot that the last pruning kept from
  var floor: int
  var runs: int
  var restarts: int
  var prunes: int

  pure val Idle: Run = { pc: "idle", live: Set(), pending: false, held: Set(), dead: Set() }
  pure val NoMake: Make = { pc: "idle", snap: NoSnap, view: Set() }

  action init = all {
    ref' = Files.mapBy(f => None),
    records' = Set(),
    rec' = Snaps.mapBy(n => "none"),
    holds' = Snaps.mapBy(n => Set()),
    durable' = { ref: Files.mapBy(f => None), records: Set() },
    objects' = Set(),
    uploaded' = Set(),
    settled' = Segments.mapBy(s => Never),
    manifest' = Snaps.mapBy(n => Absent),
    written' = Snaps.mapBy(n => Absent),
    taken' = Snaps.mapBy(n => Never),
    make' = NoMake,
    gc' = Idle,
    clock' = 0,
    dsegs' = Set(),
    dmanifests' = Set(),
    arrived' = Set(),
    pruned' = Set(),
    floor' = 0,
    runs' = 0,
    restarts' = 0,
    prunes' = 0,
  }

  def refs(r: str -> str): Set[str] = Files.map(f => r.get(f)).exclude(Set(None))
  pure def names(l: Listing): Set[str] = match l {
    | Absent => Set()
    | Names(s) => s
  }

  /// The metadata as it is applied: a commit that waits for S3 takes with
  /// it what was applied before.
  val applied: Metadata = { ref: ref, records: records }

  // The files

  /// The data of a write is uploaded before anything refers to it.
  action upload(s: str): bool = all {
    not(uploaded.contains(s)),
    uploaded' = uploaded.union(Set(s)),
    objects' = objects.union(Set(s)),
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// The commit of a write: the record of the segment and the extent.
  action write(f: str, s: str): bool = all {
    objects.contains(s),
    not(records.contains(s)),
    settled.get(s) == Never,
    ref' = ref.set(f, s),
    records' = records.union(Set(s)),
    settled' = settled.set(s, clock),
    rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// A clone: the file f refers to what the file g holds.
  action clone(f: str, g: str): bool = all {
    f != g,
    ref.get(g) != None,
    ref.get(f) != ref.get(g),
    ref' = ref.set(f, ref.get(g)),
    records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// A file is removed.
  action drop(f: str): bool = all {
    ref.get(f) != None,
    ref' = ref.set(f, None),
    records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// What is applied reaches S3.
  action sync = all {
    durable != applied,
    durable' = applied,
    ref' = ref, records' = records, rec' = rec, holds' = holds, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  // A snapshot

  action begin(n: int): bool = all {
    make.pc == "idle",
    rec.get(n) == "none",
    written.get(n) == Absent,
    Snaps.forall(k => rec.get(k) == "none" or k < n),
    rec' = rec.set(n, "pending"),
    durable' = applied,
    make' = { pc: "view", snap: n, view: Set() },
    ref' = ref, records' = records, holds' = holds, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action view = all {
    make.pc == "view",
    make' = { ...make, pc: if (HoldFirst) "hold" else "manifest", view: refs(ref) },
    taken' = taken.set(make.snap, clock + 1),
    clock' = clock + 1,
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, gc' = gc, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action hold = all {
    make.pc == "hold",
    holds' = holds.set(make.snap, make.view),
    durable' = applied,
    make' = { ...make, pc: if (HoldFirst) "manifest" else "complete" },
    ref' = ref, records' = records, rec' = rec, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action writeManifest = all {
    make.pc == "manifest",
    manifest' = manifest.set(make.snap, Names(make.view)),
    written' = written.set(make.snap, Names(make.view)),
    make' = { ...make, pc: if (HoldFirst) "complete" else "hold" },
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, taken' = taken, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action complete = all {
    make.pc == "complete",
    rec' = rec.set(make.snap, "complete"),
    durable' = applied,
    make' = NoMake,
    ref' = ref, records' = records, holds' = holds, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// A snapshot that is complete is deleted, and one that a server that
  /// went away left pending is given up: the manifest first.
  action removeManifest(n: int): bool = all {
    make.snap != n,
    rec.get(n) != "none",
    manifest.get(n) != Absent,
    manifest' = manifest.set(n, Absent),
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action removeRecord(n: int): bool = all {
    make.snap != n,
    rec.get(n) != "none",
    manifest.get(n) == Absent,
    rec' = rec.set(n, "none"),
    holds' = holds.set(n, Set()),
    durable' = applied,
    ref' = ref, records' = records, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  // The garbage collection

  val pending = Snaps.exists(n => rec.get(n) == "pending")
  val held = Snaps.map(n => holds.get(n)).flatten()

  action gcStart = all {
    gc.pc == "idle",
    runs < MaxRuns,
    runs' = runs + 1,
    gc' = { ...Idle, pc: "extents", pending: pending, held: held },
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, restarts' = restarts, prunes' = prunes,
  }

  action gcExtents = all {
    gc.pc == "extents",
    //goint:mutant a run takes a segment that a file refers to for dead
    //@model snapshot_base
    //@breaks noDangling
    //@- live: refs(ref)
    //@+ live: Set()
    gc' = { ...gc, pc: "snapshots", live: refs(ref), dead: records },
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action gcSnapshots = {
    val nowPending = if (ReadLate) pending else gc.pending
    val nowHeld = if (ReadLate) held else gc.held
    val dead = gc.dead.exclude(gc.live).exclude(if (HonourHolds) nowHeld else Set())
    all {
      gc.pc == "snapshots",
      gc' = { ...gc, pc: "delete", dead: if (HonourPending and nowPending) Set() else dead },
      ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
    }
  }

  /// What the run read is in S3 before an object goes (gc.qnt).
  action gcDelete(s: str): bool = all {
    gc.pc == "delete",
    gc.dead.contains(s),
    durable == applied,
    objects' = objects.exclude(Set(s)),
    records' = records.exclude(Set(s)),
    durable' = { ...durable, records: durable.records.exclude(Set(s)) },
    gc' = { ...gc, dead: gc.dead.exclude(Set(s)) },
    ref' = ref, rec' = rec, holds' = holds, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action gcEnd = all {
    gc.pc == "delete",
    gc' = Idle,
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  /// The server goes away at any step. What is in memory is gone; the
  /// metadata is what S3 has, and the uploads without a commit are given up.
  action restart = all {
    restarts < MaxRestarts,
    restarts' = restarts + 1,
    ref' = durable.ref,
    records' = durable.records,
    make' = NoMake,
    gc' = Idle,
    settled' = Segments.mapBy(s => if (uploaded.contains(s) and settled.get(s) == Never) clock else settled.get(s)),
    rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, manifest' = manifest, written' = written, taken' = taken, clock' = clock, dsegs' = dsegs, dmanifests' = dmanifests, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, prunes' = prunes,
  }

  // The copy of the bucket

  /// An object arrives once, whatever became of it where it was written.
  action arriveSegment(s: str): bool = all {
    WithCopy,
    uploaded.exclude(arrived).contains(s),
    arrived' = arrived.union(Set(s)),
    dsegs' = dsegs.union(Set(s)),
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dmanifests' = dmanifests, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  action arriveManifest(n: int): bool = all {
    WithCopy,
    written.get(n) != Absent,
    not(dmanifests.contains(n)),
    taken.get(n) >= floor,
    dmanifests' = dmanifests.union(Set(n)),
    ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, dsegs' = dsegs, arrived' = arrived, pruned' = pruned, floor' = floor, runs' = runs, restarts' = restarts, prunes' = prunes,
  }

  def completeAtCopy(n: int): bool = dmanifests.contains(n) and names(written.get(n)).subseteq(dsegs)

  /// Pruning keeps the snapshots from the complete one m on.
  action prune(m: int): bool = {
    val kept = dmanifests.filter(n => n >= m)
    val named = kept.map(n => names(written.get(n))).flatten()
    def old(s: str): bool = if (Margin) (settled.get(s) != Never and settled.get(s) < taken.get(m)) else true
    val gone = dsegs.exclude(named).filter(s => old(s))
    all {
      prunes < MaxPrunes,
      completeAtCopy(m),
      dmanifests.forall(n => completeAtCopy(n) implies n <= m),
      dsegs' = dsegs.exclude(gone),
      pruned' = pruned.union(gone),
      dmanifests' = kept,
      floor' = taken.get(m),
      prunes' = prunes + 1,
      ref' = ref, records' = records, rec' = rec, holds' = holds, durable' = durable, objects' = objects, uploaded' = uploaded, settled' = settled, manifest' = manifest, written' = written, taken' = taken, make' = make, gc' = gc, clock' = clock, arrived' = arrived, runs' = runs, restarts' = restarts,
    }
  }

  action step = any {
    sync,
    { nondet s = Segments.oneOf() any { upload(s), gcDelete(s), arriveSegment(s) } },
    { nondet f = Files.oneOf() nondet s = Segments.oneOf() write(f, s) },
    { nondet f = Files.oneOf() nondet g = Files.oneOf() clone(f, g) },
    { nondet f = Files.oneOf() drop(f) },
    { nondet n = Snaps.oneOf() any { begin(n), removeManifest(n), removeRecord(n), arriveManifest(n), prune(n) } },
    view, hold, writeManifest, complete,
    gcStart, gcExtents, gcSnapshots, gcEnd,
    restart,
  }

  /// The data of every file is there, now and after a restart.
  invariant noDangling = refs(ref).subseteq(objects) and refs(durable.ref).subseteq(objects)

  /// Whatever a manifest names is there, for as long as the manifest is: a
  /// snapshot can be read, and can be copied, whenever it can be seen.
  invariant snapshotWhole = Snaps.forall(n => names(manifest.get(n)).subseteq(objects))

  /// At the copy, pruning has taken nothing that a snapshot from the one
  /// it kept from on names, whether its manifest has arrived yet or not.
  invariant copyWhole = Snaps.forall(n =>
    (written.get(n) != Absent and taken.get(n) >= floor) implies names(written.get(n)).intersect(pruned) == Set())
}

/// Snapshots as they are made, against the garbage collection and restarts.
module snapshot_base {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 1,
    MaxRestarts = 1,
    MaxPrunes = 0,
    HonourPending = true,
    HonourHolds = true,
    ReadLate = true,
    HoldFirst = true,
    Margin = true,
    WithCopy = false,
  ).*
  export snapshot.*
}

/// The pruning of a copy of the bucket, against snapshots as they are made and restarts.
module snapshot_copy {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 0,
    MaxRestarts = 1,
    MaxPrunes = 1,
    HonourPending = true,
    HonourHolds = true,
    ReadLate = true,
    HoldFirst = true,
    Margin = true,
    WithCopy = true,
  ).*
  export snapshot.*
}

/// A run that reads the snapshots before the extents: a snapshot that was made in between holds what the run takes for garbage.
module snapshot_early_fails {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 1,
    MaxRestarts = 1,
    MaxPrunes = 0,
    HonourPending = true,
    HonourHolds = true,
    ReadLate = false,
    HoldFirst = true,
    Margin = true,
    WithCopy = false,
  ).*
  export snapshot.*
}

/// A run that does not look at the holds.
module snapshot_holds_fails {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 1,
    MaxRestarts = 1,
    MaxPrunes = 0,
    HonourPending = true,
    HonourHolds = false,
    ReadLate = true,
    HoldFirst = true,
    Margin = true,
    WithCopy = false,
  ).*
  export snapshot.*
}

/// The manifest written before the commit of the holds: what the view did not see comes back with a crash, and the copy has pruned it by a manifest that arrived.
module snapshot_manifest_fails {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 0,
    MaxRestarts = 1,
    MaxPrunes = 1,
    HonourPending = true,
    HonourHolds = true,
    ReadLate = true,
    HoldFirst = false,
    Margin = true,
    WithCopy = true,
  ).*
  export snapshot.*
}

/// Pruning that deletes whatever the kept snapshots do not name: a segment that was uploaded and not yet committed is named by the next snapshot.
module snapshot_margin_fails {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 0,
    MaxRestarts = 1,
    MaxPrunes = 1,
    HonourPending = true,
    HonourHolds = true,
    ReadLate = true,
    HoldFirst = true,
    Margin = false,
    WithCopy = true,
  ).*
  export snapshot.*
}

/// A run that deletes while a snapshot is pending: a segment that the view saw and a file dropped since goes before it is held.
module snapshot_pending_fails {
  import snapshot(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Snaps = Set(1, 2),
    MaxRuns = 1,
    MaxRestarts = 1,
    MaxPrunes = 0,
    HonourPending = false,
    HonourHolds = true,
    ReadLate = true,
    HoldFirst = true,
    Margin = true,
    WithCopy = false,
  ).*
  export snapshot.*
}
