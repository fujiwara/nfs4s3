/// A program saves a document: it writes a new file and renames it over
/// the old one.  The server answers before S3 has the changes (--async
/// all), and can go away at any step.
///
/// A write stays in the buffer of the file.  A flush takes what the buffer
/// holds, uploads it, and applies the commit that makes the file refer to
/// it.  A rename applies a commit.  Commits reach S3 in the order in which
/// they were applied (lazy.qnt), some time later; what the next server
/// finds is a prefix of them.
///
/// Waits is what the rename of a file over another waits for:
///   "applied"   the commit of a flush of what the file held when the
///               rename was asked for is applied;
///   "uploaded"  that data is uploaded, and its commit may come later:
///               wrong;
///   "nothing"   as nfs4s3 was.
///
/// Another program may write the file once more while it is renamed.  The
/// rename does not wait for that write: it was not finished when the
/// rename was asked for.  What the buffer holds is the whole file, so a
/// flush of a later write has the earlier ones.
///
/// Not in the model: a flush that fails (its data goes back to the buffer,
/// and the rename fails), and modes in which the rename itself waits for
/// S3, where the order is the same.
module save {
  const Waits: str

  /// what the program does next
  var pc: str
  /// the write that the buffer holds and no flush took; 0: none
  var buf: int
  /// the write that a flush took; 0: no flush under way
  var flight: int
  /// the writes whose data is in S3
  var stored: Set[int]
  /// the commits in the local database: a write, or Rename
  var applied: List[int]
  /// how many of them are in S3
  var durable: int

  pure val Rename = 0
  pure val Writes = Set(1, 2)

  action init = all {
    pc' = "write", buf' = 0, flight' = 0, stored' = Set(), applied' = List(), durable' = 0,
  }

  def has(p: int => bool): bool = applied.indices().exists(i => p(applied[i]))

  /// The program writes the new file, and closes it: that waits for nothing.
  action write = all {
    pc == "write",
    buf' = 1,
    pc' = "rename",
    flight' = flight, stored' = stored, applied' = applied, durable' = durable,
  }

  /// Someone else writes the file again, after the rename was asked for.
  action late = all {
    pc != "write",
    buf != 2 and flight != 2,
    not(has(x => x == 2)),
    buf' = 2,
    pc' = pc, flight' = flight, stored' = stored, applied' = applied, durable' = durable,
  }

  /// A flush, by its timer or for the rename: one at a time for a file.
  action flushBegin = all {
    flight == 0,
    buf != 0,
    flight' = buf,
    buf' = 0,
    pc' = pc, stored' = stored, applied' = applied, durable' = durable,
  }

  /// The data is in S3 before any metadata refers to it.
  action flushUpload = all {
    flight != 0,
    not(stored.contains(flight)),
    stored' = stored.union(Set(flight)),
    pc' = pc, buf' = buf, flight' = flight, applied' = applied, durable' = durable,
  }

  action flushApply = all {
    //goint:mutant a flush commits before its data is in S3
    //@model save_base
    //@breaks referredIsStored
    //@- stored.contains(flight),
    //@+ flight != 0,
    stored.contains(flight),
    applied' = applied.append(flight),
    flight' = 0,
    pc' = pc, buf' = buf, stored' = stored, durable' = durable,
  }

  val flushed = has(x => Writes.contains(x))

  val ready =
    if (Waits == "applied") flushed
    else if (Waits == "uploaded") stored != Set()
    else true

  action doRename = all {
    pc == "rename",
    ready,
    applied' = applied.append(Rename),
    pc' = "done",
    buf' = buf, flight' = flight, stored' = stored, durable' = durable,
  }

  /// The commits reach S3 in their order.
  action upload = {
    nondet n = (durable + 1).to(applied.length()).oneOf()
    all {
      //goint:mutant an upload counts a commit that is not there
      //@model save_base
      //@breaks typeOK
      //@- durable' = n,
      //@+ durable' = n + 1,
      durable' = n,
      pc' = pc, buf' = buf, flight' = flight, stored' = stored, applied' = applied,
    }
  }

  action step = any { write, late, flushBegin, flushUpload, flushApply, doRename, upload }

  /// What the next server finds, if this one goes away now.
  val found = 0.to(durable - 1).map(i => applied[i])

  invariant typeOK = durable <= applied.length()

  /// No commit refers to data that is not in S3.
  invariant referredIsStored = applied.indices().forall(i => Writes.contains(applied[i]) implies stored.contains(applied[i]))

  /// The document is the old one, or it is the new file with what was
  /// written to it: never the new file without its data.
  invariant oldOrNew = found.contains(Rename) implies found.intersect(Writes) != Set()
}

/// The rename waits until a flush of the file is applied: holds.
module save_base {
  import save(Waits = "applied").*
  export save.*
}

/// As it was: the rename does not look at what is buffered for the file.
module save_fails {
  import save(Waits = "nothing").*
  export save.*
}

/// The rename waits for the upload of the data, and not for its commit.
module save_uploaded_fails {
  import save(Waits = "uploaded").*
  export save.*
}
