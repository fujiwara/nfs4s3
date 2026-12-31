/// The garbage collection of segments against flushes.
///
/// File data is in segments, objects that are written once.  A flush
/// uploads a segment and commits then, in one commit of the metadata, the
/// record of the segment and the extent of a file that points into it.  A
/// segment can hold the data of several flushes, which commit one by one.
///
/// A run of the garbage collection (vfs.FS.GC):
///
///   - reads the records of the segments, then the extents, and deletes
///     the segments that no extent points to: the object first, then the
///     record;
///   - lists the objects and deletes those without a record (strays: what
///     an upload leaves when its commit never happens).
///
/// Both would take a segment whose flushes have not all committed yet for
/// garbage.  So every flush is a flight, numbered in the order they begin,
/// and a segment remembers the number of the next flight when it was
/// created: until all flights with a lower number have ended, the run
/// leaves the segment alone (vfs.flights).  A restart forgets the flights,
/// and ends the flushes with them.
///
/// Which segments are in flight must be asked after the records were read
/// (SettleLate).  Asked before, as nfs4s3 did until this model was
/// written, a segment that is created and recorded in between is judged
/// by the extents although one of its flushes has yet to commit.
///
/// A segment without references is only deleted by a run when an earlier
/// run saw it so, which stands for the grace time (Grace).  That is there
/// for the readers that found the segment referenced, and nothing here
/// depends on it: the properties hold without.  It happened to cover the
/// mistake above.
///
/// UseFlights = FALSE is a garbage collection without flights, which is
/// wrong.
///
/// A change of the metadata is applied to the local database first and is
/// in S3 some time later (Sync); whoever made it waits for that.  A
/// restart restores what S3 has.  The run does not wait with those who
/// change: it reads what is applied.  So before it deletes an object it
/// must wait until what it read is in S3 (WaitDurable), or a restart
/// brings back an extent that points to the object it deleted.  nfs4s3
/// waited only with --async, where the wait was known to be needed.
///
/// Some of the flushes are moves (Moves): the repacking of a segment, the
/// merging of small segments and the move of inline data to a segment.  A
/// move reads what a file holds, without a lock that lasts, copies it into
/// a new segment as a flush does, and points the file there.  The file may
/// have been written or removed meanwhile, so the commit of a move, under
/// the lock of the file, changes nothing unless the file still holds
/// exactly what the move read (CheckMove).  What a file holds is the flush
/// that wrote it (src), which stands for the place in the segment: two
/// flushes of a file can share a segment.
///
/// Some of the flushes are copies (Copies): COPY of NFSv4.2.  A copy reads
/// what another file holds, has S3 copy the object of that segment to a
/// new segment (CopyObject), and commits the record of the new segment
/// and the extent of its own file, as a flush does.  It needs no check at
/// its commit: the file gets what the other file held when the copy read
/// it.  The new object exists before anything points to it, like an
/// upload, so the copy is a flight and the new segment remembers the
/// number of the next one.  CopyFlight = FALSE is a copy that is not,
/// which is wrong: the run takes the new object for a stray.  The object
/// that is copied may be gone by then, deleted by a run after the other
/// file was removed; the copy then fails and ends.
///
/// Some of the flushes are clones (Clones): CLONE of NFSv4.2.  A clone
/// uploads nothing: under the locks of both files it reads what the other
/// file holds and points its own file to the same place of the same
/// segment.  So a reference to a segment that is long settled appears at
/// a file that had none, and the other file can lose its own right after.
/// The run reads the extents file by file (ScanByFile), not at once: it
/// can pass the one file before the clone and the other after its removal
/// and see no reference at all.  So a clone is a flight too, and notes
/// the segment it is about to refer to before its commit (NoteClones):
/// the segment is in flight until the clone ends, and the run, after it
/// has read the extents, leaves alone the segments that were noted since
/// it asked for those in flight (AskAgain).  Either alone is wrong.
///
/// A file that is removed is gone with its number, and a flush of it that
/// was under way finds no file at its commit (Removals).  It commits the
/// record of its segment and no extent: the segment is known, and garbage
/// unless another flush put data of a file there.  That commit is like any
/// other: applied first and in S3 later, and whoever made it need not hold
/// a lock until then.  CheckGone = FALSE is a flush that does not look
/// whether its file is still there, which is wrong: it gives data to a
/// file that was removed.
///
/// Not in the model: time, and so the readers, and the age below which a
/// stray is kept, which guards against the uploads of a server that was
/// taken over and still runs.
module gc {
  const Files: Set[str]
  const Segments: Set[str]
  const Flushes: Set[str]
  /// of the garbage collection
  const MaxRuns: int
  const MaxRestarts: int
  const UseFlights: bool
  /// ask which segments are in flight after reading the records
  const SettleLate: bool
  /// delete only what an earlier run saw without references
  const Grace: bool
  /// delete an object only when what the run read is in S3
  const WaitDurable: bool
  /// the flushes that move what a file holds and write nothing new
  const Moves: Set[str]
  /// a move commits only when the file holds what it read
  const CheckMove: bool
  /// the flushes that copy what another file holds
  const Copies: Set[str]
  /// the segment of a copy is in flight until the copy ends
  const CopyFlight: bool
  /// the flushes that point a file to what another file holds
  const Clones: Set[str]
  /// a clone notes the segment before its commit
  const NoteClones: bool
  /// the run leaves alone what was noted while it read the extents
  const AskAgain: bool
  /// the run reads the extents of one file at a time
  const ScanByFile: bool
  /// files are removed while flushes of them are under way
  const Removals: bool
  /// a flush whose file was removed commits no extent
  const CheckGone: bool

  /// No file, segment or flush has this name: it stands for none.
  pure val None = ""
  /// A segment that no flight was noted for.
  pure val Unborn = -1

  type Flush = { pc: str, file: str, seg: str, seq: int, origin: str, data: str, other: str, gone: bool }
  /// noted: the segments that clones noted since the run asked which are in
  /// flight. scanned and live: the files whose extents the run has read,
  /// and the segments they pointed to.
  type Run = {
    pc: str, unsettled: Set[str], judged: Set[str], dead: Set[str], listed: Set[str], stray: str, read: int,
    noted: Set[str], scanned: Set[str], live: Set[str],
  }
  type Durable = { extent: str -> str, src: str -> str, records: Set[str], changes: int }

  /// per file, the segment its data is in: metadata, as applied
  var extent: str -> str
  /// per file, the flush whose data it holds: metadata, as applied
  var src: str -> str
  /// per file, the flush that wrote it last, or None when it was removed since
  var latest: str -> str
  /// the segments that have a record: metadata, as applied
  var records: Set[str]
  /// the metadata that is in S3: extent, records and the number of its changes
  var durable: Durable
  /// how many changes of the metadata were applied
  var changes: int
  /// the segments whose object exists
  var objects: Set[str]
  /// the segments that were ever created
  var created: Set[str]
  /// the segments that were ever uploaded
  var uploaded: Set[str]
  /// per flush, its step, file, segment and flight number
  var flush: str -> Flush
  /// per segment, the number of the next flight at its creation: in memory
  var born: str -> int
  /// the number of the next flight: in memory
  var nextSeq: int
  /// the run in progress: in memory
  var gc: Run
  /// the segments the last run saw without references: in memory
  var seenDead: Set[str]
  var runs: int
  var restarts: int

  pure val Idle: Run = {
    pc: "idle", unsettled: Set(), judged: Set(), dead: Set(), listed: Set(), stray: None, read: 0,
    noted: Set(), scanned: Set(), live: Set(),
  }
  pure val NewFlush: Flush = { pc: "new", file: None, seg: None, seq: 0, origin: None, data: None, other: None, gone: false }

  action init = all {
    extent' = Files.mapBy(f => None),
    src' = Files.mapBy(f => None),
    latest' = Files.mapBy(f => None),
    records' = Set(),
    durable' = { extent: Files.mapBy(f => None), src: Files.mapBy(f => None), records: Set(), changes: 0 },
    changes' = 0,
    objects' = Set(),
    created' = Set(),
    uploaded' = Set(),
    flush' = Flushes.mapBy(x => NewFlush),
    born' = Segments.mapBy(s => Unborn),
    nextSeq' = 0,
    gc' = Idle,
    seenDead' = Set(),
    runs' = 0,
    restarts' = 0,
  }

  /// What a file holds, and nothing for no file.
  def held(f: str): str = if (Files.contains(f)) extent.get(f) else None
  def source(f: str): str = if (Files.contains(f)) src.get(f) else None

  /// The flights that have not ended.
  val active = Flushes.filter(y => Set("begun", "packed", "noted", "committed").contains(flush.get(y).pc)).map(y => flush.get(y).seq)

  /// A segment that may still gain references.
  def inFlight(s: str): bool = UseFlights and born.get(s) != Unborn and active.exists(q => q < born.get(s))

  /// A clone holds the locks of its two files from its note to its commit.
  def locked(f: str): bool = Clones.exists(x => flush.get(x).pc == "noted" and Set(flush.get(x).file, flush.get(x).other).contains(f))

  // Flushes

  /// A write has its own data. A move reads what the file holds.
  action begin(x: str, f: str): bool = all {
    flush.get(x).pc == "new",
    not(Copies.union(Clones).contains(x)),
    Moves.contains(x) implies extent.get(f) != None,
    flush' = flush.set(x, {
      pc: "begun", file: f, seg: None, seq: nextSeq,
      origin: if (Moves.contains(x)) extent.get(f) else None,
      data: if (Moves.contains(x)) src.get(f) else x, other: None, gone: false,
    }),
    nextSeq' = nextSeq + 1,
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, born' = born, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// A copy to the file f reads what the file g holds.
  action beginCopy(x: str, f: str, g: str): bool = all {
    flush.get(x).pc == "new",
    Copies.contains(x),
    f != g,
    extent.get(g) != None,
    flush' = flush.set(x, {
      pc: "begun", file: f, seg: None, seq: nextSeq,
      origin: extent.get(g), data: src.get(g), other: None, gone: false,
    }),
    nextSeq' = nextSeq + 1,
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, born' = born, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// S3 copies the object of the segment that was read to a new segment.
  action copyObject(x: str, s: str): bool = all {
    Copies.contains(x),
    flush.get(x).pc == "begun",
    not(created.contains(s)),
    objects.contains(flush.get(x).origin),
    //goint:mutant a copy makes an object of a segment that was never created
    //@model gc_copy
    //@breaks typeOK
    //@- created' = created.union(Set(s)),
    //@+ created' = created,
    created' = created.union(Set(s)),
    uploaded' = uploaded.union(Set(s)),
    objects' = objects.union(Set(s)),
    born' = born.set(s, if (CopyFlight) nextSeq else Unborn),
    flush' = flush.setBy(x, fl => { ...fl, pc: "packed", seg: s }),
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// A clone of the file g to the file f begins: a flight, and nothing else.
  action beginClone(x: str, f: str, g: str): bool = all {
    flush.get(x).pc == "new",
    Clones.contains(x),
    f != g,
    flush' = flush.set(x, {
      pc: "begun", file: f, seg: None, seq: nextSeq,
      origin: None, data: None, other: g, gone: false,
    }),
    nextSeq' = nextSeq + 1,
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, born' = born, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// Under the locks of both files, the clone reads what the other file
  /// holds and notes the segment.
  action noteClone(x: str): bool = {
    val s = held(flush.get(x).other)
    all {
      Clones.contains(x),
      flush.get(x).pc == "begun",
      s != None,
      flush' = flush.setBy(x, fl => { ...fl, pc: "noted", seg: s, origin: s, data: source(fl.other) }),
      born' = if (NoteClones) born.set(s, nextSeq) else born,
      gc' = if (NoteClones) { ...gc, noted: gc.noted.union(Set(s)) } else gc,
      extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
    }
  }

  /// The commit of a clone, still under the locks: the other file holds
  /// what was read.
  action commitClone(x: str): bool = {
    val fl = flush.get(x)
    all {
      Clones.contains(x),
      fl.pc == "noted",
      held(fl.other) == fl.origin,
      source(fl.other) == fl.data,
      extent' = extent.set(fl.file, fl.seg),
      src' = src.set(fl.file, fl.data),
      latest' = latest.set(fl.file, fl.data),
      flush' = flush.set(x, { ...fl, pc: "committed" }),
      changes' = changes + 1,
      records' = records, durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
    }
  }

  /// The packer puts the data of the flushes that wait into a new segment.
  action pack(s: str, xs: Set[str]): bool = all {
    not(created.contains(s)),
    xs != Set(),
    xs.intersect(Copies.union(Clones)) == Set(),
    xs.forall(x => flush.get(x).pc == "begun"),
    created' = created.union(Set(s)),
    born' = born.set(s, nextSeq),
    flush' = Flushes.mapBy(x => if (xs.contains(x)) { ...flush.get(x), pc: "packed", seg: s } else flush.get(x)),
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, uploaded' = uploaded, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action upload(s: str): bool = all {
    created.exclude(uploaded).contains(s),
    Flushes.exists(x => flush.get(x).pc == "packed" and flush.get(x).seg == s),
    uploaded' = uploaded.union(Set(s)),
    objects' = objects.union(Set(s)),
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, created' = created, flush' = flush, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// The commit of a flush: the record of the segment and the extent.
  action commit(x: str): bool = {
    val fl = flush.get(x)
    val f = fl.file
    // The file holds what the move read.
    val same = held(f) == fl.origin and source(f) == fl.data
    val skipped = Moves.contains(x) and CheckMove and not(same)
    all {
      fl.pc == "packed",
      uploaded.contains(fl.seg),
      not(locked(f)),
      not(CheckGone and fl.gone),
      //goint:mutant a flush commits its extent without the record of the segment
      //@model gc_base
      //@breaks recorded
      //@- records' = records.union(Set(fl.seg)),
      //@+ records' = records,
      records' = records.union(Set(fl.seg)),
      extent' = if (skipped) extent else extent.set(f, fl.seg),
      src' = if (skipped) src else src.set(f, fl.data),
      // What a flush of a removed file writes was not written to the file
      // that has the name now.
      latest' = if (Moves.contains(x) or fl.gone) latest else latest.set(f, fl.data),
      flush' = flush.set(x, { ...fl, pc: "committed" }),
      changes' = changes + 1,
      durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
    }
  }

  /// The commit of a flush whose file was removed: the record of the
  /// segment alone.
  action commitGone(x: str): bool = {
    val fl = flush.get(x)
    all {
      CheckGone,
      fl.pc == "packed",
      fl.gone,
      uploaded.contains(fl.seg),
      records' = records.union(Set(fl.seg)),
      flush' = flush.set(x, { ...fl, pc: "committed" }),
      changes' = changes + 1,
      extent' = extent, src' = src, latest' = latest, durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
    }
  }

  /// The flight ends, after the commit or without one.
  action end(x: str): bool = all {
    Set("begun", "packed", "noted", "committed").contains(flush.get(x).pc),
    flush' = flush.setBy(x, fl => { ...fl, pc: "done" }),
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// A file is removed or truncated.
  action drop(f: str): bool = all {
    extent.get(f) != None,
    not(locked(f)),
    extent' = extent.set(f, None),
    src' = src.set(f, None),
    latest' = latest.set(f, None),
    changes' = changes + 1,
    records' = records, durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// A file is removed: the flushes of it that are under way find it gone.
  /// What is written to the name afterwards is another file.
  action remove(f: str): bool = {
    def underWay(x: str): bool = flush.get(x).file == f and Set("begun", "packed").contains(flush.get(x).pc)
    all {
      Removals,
      not(locked(f)),
      Flushes.exists(x => underWay(x) and not(flush.get(x).gone)),
      extent' = extent.set(f, None),
      src' = src.set(f, None),
      latest' = latest.set(f, None),
      flush' = Flushes.mapBy(x => if (underWay(x)) { ...flush.get(x), gone: true } else flush.get(x)),
      changes' = changes + 1,
      records' = records, durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
    }
  }

  // The garbage collection

  action gcStart = all {
    gc.pc == "idle",
    runs < MaxRuns,
    runs' = runs + 1,
    gc' = { ...Idle, pc: "records", unsettled: if (SettleLate) Set() else Segments.filter(s => inFlight(s)) },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, restarts' = restarts,
  }

  action gcRecords = all {
    gc.pc == "records",
    gc' = {
      ...gc, pc: if (SettleLate) "settle" else "extents", judged: records.exclude(gc.unsettled),
      noted: if (SettleLate) gc.noted else Set(),
    },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcSettle = all {
    gc.pc == "settle",
    gc' = { ...gc, pc: "extents", judged: gc.judged.filter(s => not(inFlight(s))), noted: Set() },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// The extents of one file.
  action gcScan(f: str): bool = all {
    ScanByFile,
    gc.pc == "extents",
    not(gc.scanned.contains(f)),
    gc' = { ...gc, scanned: gc.scanned.union(Set(f)), live: gc.live.union(Set(extent.get(f))) },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcExtents = {
    val live = if (ScanByFile) gc.live else Files.map(f => extent.get(f))
    val dead = gc.judged.exclude(live).exclude(if (AskAgain) gc.noted else Set())
    all {
      gc.pc == "extents",
      ScanByFile implies gc.scanned == Files,
      gc' = { ...gc, pc: "delete", dead: if (Grace) dead.intersect(seenDead) else dead, read: changes },
      seenDead' = dead,
      extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, runs' = runs, restarts' = restarts,
    }
  }

  /// The object first, then the record.
  action gcDeleteObject(s: str): bool = all {
    gc.pc == "delete",
    gc.dead.contains(s),
    WaitDurable implies durable.changes >= gc.read,
    objects' = objects.exclude(Set(s)),
    gc' = { ...gc, pc: "delete-record", stray: s },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcDeleteRecord = all {
    gc.pc == "delete-record",
    records' = records.exclude(Set(gc.stray)),
    changes' = changes + 1,
    gc' = { ...gc, pc: "delete", dead: gc.dead.exclude(Set(gc.stray)), stray: None },
    extent' = extent, src' = src, latest' = latest, durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcList = all {
    gc.pc == "delete",
    gc.dead == Set(),
    gc' = { ...gc, pc: "strays", listed: objects },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// Of each object: is it in flight, then has it a record, then delete it.
  action gcStrayFlight(s: str): bool = all {
    gc.pc == "strays",
    gc.listed.contains(s),
    gc' = {
      ...gc, listed: gc.listed.exclude(Set(s)),
      pc: if (inFlight(s)) "strays" else "stray-record",
      stray: if (inFlight(s)) None else s,
    },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcStrayRecord = all {
    gc.pc == "stray-record",
    gc' = {
      ...gc, pc: if (records.contains(gc.stray)) "strays" else "stray-delete",
      stray: if (records.contains(gc.stray)) None else gc.stray,
    },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcStrayDelete = all {
    gc.pc == "stray-delete",
    objects' = objects.exclude(Set(gc.stray)),
    gc' = { ...gc, pc: "strays", stray: None },
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action gcEnd = all {
    gc.pc == "strays",
    gc.listed == Set(),
    gc' = Idle,
    extent' = extent, src' = src, latest' = latest, records' = records, durable' = durable, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  /// The server goes away at any step. What is in memory is gone, and the
  /// flushes with it.
  action restart = all {
    restarts < MaxRestarts,
    restarts' = restarts + 1,
    flush' = Flushes.mapBy(x => if (flush.get(x).pc == "new") flush.get(x) else { ...flush.get(x), pc: "done" }),
    born' = Segments.mapBy(s => Unborn),
    nextSeq' = 0,
    gc' = Idle,
    seenDead' = Set(),
    extent' = durable.extent,
    src' = durable.src,
    latest' = durable.src,
    records' = durable.records,
    changes' = durable.changes,
    durable' = durable, objects' = objects, created' = created, uploaded' = uploaded, runs' = runs,
  }

  /// What is applied reaches S3.
  action sync = all {
    durable.changes != changes,
    durable' = { extent: extent, src: src, records: records, changes: changes },
    extent' = extent, src' = src, latest' = latest, records' = records, changes' = changes, objects' = objects, created' = created, uploaded' = uploaded, flush' = flush, born' = born, nextSeq' = nextSeq, gc' = gc, seenDead' = seenDead, runs' = runs, restarts' = restarts,
  }

  action step = any {
    sync,
    { nondet x = Flushes.oneOf() nondet f = Files.oneOf() begin(x, f) },
    { nondet x = Flushes.oneOf() nondet f = Files.oneOf() nondet g = Files.oneOf() any { beginCopy(x, f, g), beginClone(x, f, g) } },
    { nondet x = Flushes.oneOf() nondet s = Segments.oneOf() copyObject(x, s) },
    { nondet s = Segments.oneOf() nondet xs = Flushes.powerset().oneOf() pack(s, xs) },
    { nondet s = Segments.oneOf() any { upload(s), gcDeleteObject(s), gcStrayFlight(s) } },
    { nondet x = Flushes.oneOf() any { commit(x), commitGone(x), end(x), noteClone(x), commitClone(x) } },
    { nondet f = Files.oneOf() any { drop(f), remove(f), gcScan(f) } },
    gcStart, gcRecords, gcSettle, gcExtents, gcDeleteRecord, gcList,
    gcStrayRecord, gcStrayDelete, gcEnd,
    restart,
  }

  invariant typeOK = and {
    Files.forall(f => Segments.union(Set(None)).contains(extent.get(f))),
    records.subseteq(Segments),
    objects.subseteq(uploaded),
    uploaded.subseteq(created),
    created.subseteq(Segments),
  }

  /// The data of every file is there: as the server sees it now, and as
  /// the next one sees it after a restart.
  invariant noDangling = and {
    Files.forall(f => extent.get(f) != None implies objects.contains(extent.get(f))),
    Files.forall(f => durable.extent.get(f) != None implies objects.contains(durable.extent.get(f))),
  }

  /// A file holds what was written to it last, and nothing when it was
  /// removed: a move changes where the data is, not the data.
  invariant current = Files.forall(f => src.get(f) == latest.get(f) and (extent.get(f) == None iff src.get(f) == None))

  /// A segment that an extent points to has its record: the garbage
  /// collection finds every segment that is in use.
  invariant recorded = Files.forall(f => extent.get(f) != None implies records.contains(extent.get(f)))
}

/// The garbage collection as it was, with the grace time: a file is removed,
/// the run reads that before it is in S3, sees the segment without
/// references twice, and deletes the object. A restart brings the file back.
module gc_applied_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = true,
    WaitDurable = false,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// The garbage collection as it is, without the grace time: holds against
/// flushes at any step and restarts.
module gc_base {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// One of the flushes is a clone, and the run reads the extents file by file:
/// holds.
module gc_clone {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set("x2"),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = true,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// A clone that does not note the segment it refers to: the run passes its
/// file before the clone and the other file after its removal. Violated.
module gc_clone_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set("x2"),
    NoteClones = false,
    AskAgain = true,
    ScanByFile = true,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// A clone that notes the segment, and a run that asks only once, before it
/// reads the extents: the clone begins and ends while it reads. Violated.
module gc_clone_once_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set("x2"),
    NoteClones = true,
    AskAgain = false,
    ScanByFile = true,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// One of the flushes is a copy of what another file holds: holds.
module gc_copy {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set("x2"),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// A copy that is not a flight: the run deletes the new object as a stray
/// before the copy commits, and the file points to nothing.
module gc_copy_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set("x2"),
    CopyFlight = false,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// As it was, without the grace time (--gc-grace 0): a segment that was
/// created after the flights were asked for is judged while a flush with
/// data in it has yet to commit.
module gc_early_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = false,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// Without the flights: a segment is deleted between its upload and the
/// commit of a flush that has data in it.
module gc_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = false,
    SettleLate = true,
    Grace = true,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// As it is, with files that are removed while flushes of them are under
/// way: such a flush commits the record of its segment and no extent.
module gc_gone {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = true,
    CheckGone = true,
  ).*
  export gc.*
}

/// A flush that does not look whether its file is still there: it gives
/// data to a file that was removed.
module gc_gone_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = true,
    CheckGone = false,
  ).*
  export gc.*
}

/// As it was, asking for the flights before reading the records, with the
/// grace time: holds, by the grace time alone.
module gc_grace {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = false,
    Grace = true,
    WaitDurable = true,
    Moves = Set(),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// One of the flushes is a move: holds.
module gc_move {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set("x2"),
    CheckMove = true,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}

/// A move that commits without looking: the file was removed, or written,
/// after the move read it, and gets back what it held before.
module gc_move_fails {
  import gc(
    Files = Set("f", "g"),
    Segments = Set("s1", "s2"),
    Flushes = Set("x1", "x2"),
    MaxRuns = 2,
    MaxRestarts = 1,
    UseFlights = true,
    SettleLate = true,
    Grace = false,
    WaitDurable = true,
    Moves = Set("x2"),
    CheckMove = false,
    Copies = Set(),
    CopyFlight = true,
    Clones = Set(),
    NoteClones = true,
    AskAgain = true,
    ScanByFile = false,
    Removals = false,
    CheckGone = true,
  ).*
  export gc.*
}
