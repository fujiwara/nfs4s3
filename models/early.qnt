/// Callers that wait for S3 and callers that do not, on one file system.
///
/// The changes are applied to the metadata in one order and reach S3 in
/// that order (lazy.qnt): an upload carries everything applied before it.
/// A caller that does not wait is answered when its change is applied; a
/// timer uploads it later.  A caller that waits is answered when its
/// change is in S3.  One that waits and has nothing to change itself, as
/// the commit of a file whose writes a flush has already applied, asks the
/// store to upload what is applied, and is answered then.
///
/// A file system where nobody was ever answered early does not ask: it
/// would cost a turn of the commit loop for nothing.  The file system
/// keeps a mark that says whether a change was answered early, and asks
/// only with the mark.
///
/// MarkFirst: the mark is set before the change is applied.  Set after
/// it, a caller that waits comes between the two, finds no mark, and is
/// told that everything before it is in S3.
///
/// A crash leaves what is in S3, and a process without the mark.
module early {
  const MaxChanges: int
  const MarkFirst: bool

  /// how many changes are in the metadata
  var applied: int
  /// how many of them are in S3
  var durable: int
  /// a change was answered early, or is about to be
  var mark: bool
  /// where the caller that does not wait is
  var half: bool
  /// how many changes a caller that waits was told are in S3
  var told: int
  /// how many changes were made in all, to bound the model
  var changes: int

  pure def max(a: int, b: int): int = if (a > b) a else b

  action init = all {
    applied' = 0, durable' = 0, mark' = false, half' = false, told' = 0, changes' = 0,
  }

  /// The caller that does not wait takes the first of its two steps.
  action earlyBegin = all {
    not(half),
    changes < MaxChanges,
    changes' = changes + 1,
    half' = true,
    mark' = if (MarkFirst) true else mark,
    applied' = if (MarkFirst) applied else applied + 1,
    durable' = durable, told' = told,
  }

  /// It takes the second. It is answered when its change is applied.
  action earlyEnd = all {
    half,
    half' = false,
    applied' = if (MarkFirst) applied + 1 else applied,
    mark' = if (MarkFirst) mark else true,
    durable' = durable, told' = told, changes' = changes,
  }

  /// A caller that waits changes something: the upload of its change
  /// carries what was applied before.
  action waitChange = all {
    changes < MaxChanges,
    changes' = changes + 1,
    applied' = applied + 1,
    durable' = applied + 1,
    told' = max(told, applied + 1),
    mark' = mark, half' = half,
  }

  /// A caller that waits has nothing to change: with the mark it asks the
  /// store to upload what is applied.
  action waitNothing = all {
    told' = max(told, applied),
    //goint:mutant a caller with nothing to change never asks for an upload
    //@model early_base
    //@breaks waitedDurable
    //@- durable' = if (mark) applied else durable,
    //@+ durable' = durable,
    durable' = if (mark) applied else durable,
    applied' = applied, mark' = mark, half' = half, changes' = changes,
  }

  /// The time that changes may wait for their upload is over.
  action timer = all {
    durable < applied,
    durable' = applied,
    applied' = applied, mark' = mark, half' = half, told' = told, changes' = changes,
  }

  action crash = all {
    //goint:mutant a crash loses what is in S3
    //@model early_base
    //@breaks typeOK
    //@- applied' = durable,
    //@+ applied' = 0,
    applied' = durable,
    mark' = false,
    half' = false,
    durable' = durable, told' = told, changes' = changes,
  }

  action step = any { earlyBegin, earlyEnd, waitChange, waitNothing, timer, crash }

  invariant typeOK = durable <= applied
  /// A caller that waits was told the truth.
  invariant waitedDurable = told <= durable
}

/// The mark is set before the change that is answered early is applied: holds.
module early_base {
  import early(MaxChanges = 4, MarkFirst = true).*
  export early.*
}

/// The mark is set after the change is applied: a caller that waits comes
/// between the two and is answered without an upload.
module early_fails {
  import early(MaxChanges = 4, MarkFirst = false).*
  export early.*
}
