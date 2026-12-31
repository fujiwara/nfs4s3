/// The commit loop of the metadata store: which requests it answers, and
/// what is in S3 by then.
///
/// A request is a batch that waits for S3 (Commit), a batch that is
/// answered when it is applied to the local database (CommitLazy), or no
/// batch at all (Sync), which asks that everything applied before it be in
/// S3.  The loop takes the requests that wait, applies their batches in
/// one transaction and answers the lazy ones.  The others join the next
/// group.
///
/// One upload is under way at a time, and the loop goes on taking requests
/// meanwhile.  An upload begins when none is under way and the next group
/// has someone who waits, or the timer of the lazy batches fired, or the
/// store ends.  It takes with it what was applied when it began: what is
/// applied after that may or may not be in it.  When it has arrived, the
/// group that began it is answered.  A group with nothing to upload, by
/// the count of the loop, is answered without an upload.
///
/// An upload is tried until it succeeds.  Only the end of the store ends
/// the tries: then the group is answered with an error, and its batches,
/// and those of lazy requests before it, are applied and not in S3.
///
/// Sticky: after an upload was given up, every later request is refused.
/// Without it, as nfs4s3 was, the count of what is not synced forgot the
/// batches of the group that was given up, and a Sync behind it was
/// answered as if there were nothing to upload.
///
/// Joins: a request that is taken while an upload is under way is answered
/// with that upload.  That is wrong, and what the loop must not do now
/// that it takes requests during an upload: the upload began before the
/// batch was applied.
///
/// Not in the model: the pipeline, with which an upload counts as begun
/// for the next one before it has arrived (takeover.qnt has it), and
/// fencing, after which no group is applied.
module lazy {
  const MaxBatches: int
  const Sticky: bool
  const Joins: bool

  /// how many batches are in the local database
  var applied: int
  /// how many of them are in S3
  var durable: int
  /// the count of the loop: batches applied since the last upload began
  var unsynced: int
  /// someone in the next group waits for S3
  var waits: bool
  /// the timer of the lazy batches fired
  var due: bool
  /// an upload is under way
  var uploading: bool
  /// how many batches were applied when it began
  var cover: int
  /// how many batches the group it answers is behind; 0: nobody waits
  var answer: int
  /// how many batches the requests that were told "in S3" were behind
  var promised: int
  /// the store is asked to end
  var closing: bool
  /// an upload was given up
  var failed: bool
  /// the loop has ended
  var done: bool

  action init = all {
    applied' = 0, durable' = 0, unsynced' = 0, waits' = false, due' = false, uploading' = false,
    cover' = 0, answer' = 0, promised' = 0, closing' = false, failed' = false, done' = false,
  }

  pure def max(a: int, b: int): int = if (a > b) a else b

  val refuses = Sticky and failed

  /// The loop takes some requests, also while an upload is under way.
  action take = {
    nondet kinds = Set("commit", "lazy", "sync").powerset().oneOf()
    val batches = kinds.intersect(Set("commit", "lazy")).size()
    val now = applied + batches
    val w = kinds.intersect(Set("commit", "sync")) != Set()
    val joins = Joins and uploading and w
    all {
      not(done),
      kinds != Set(),
      refuses or now <= MaxBatches,
      applied' = if (refuses) applied else now,
      answer' = if (not(refuses) and joins) now else answer,
      unsynced' = if (refuses or joins) unsynced else unsynced + batches,
      waits' = if (refuses or joins) waits else (waits or w),
      durable' = durable, due' = due, uploading' = uploading, cover' = cover, promised' = promised, closing' = closing, failed' = failed, done' = done,
    }
  }

  /// The time that lazy batches may wait is over.
  action timer = all {
    not(done),
    unsynced > 0,
    not(due),
    due' = true,
    applied' = applied, durable' = durable, unsynced' = unsynced, waits' = waits, uploading' = uploading, cover' = cover, answer' = answer, promised' = promised, closing' = closing, failed' = failed, done' = done,
  }

  /// No upload is under way and the next group has a reason for one.
  action begin = all {
    not(done),
    not(uploading),
    not(refuses),
    waits or due or (closing and unsynced > 0),
    waits' = false,
    due' = false,
    // Nothing to upload, by the count.
    promised' = if (unsynced == 0 and waits) max(promised, applied) else promised,
    uploading' = if (unsynced == 0) uploading else true,
    cover' = if (unsynced == 0) cover else applied,
    answer' = if (unsynced == 0) answer else if (waits) applied else 0,
    unsynced' = 0,
    applied' = applied, durable' = durable, closing' = closing, failed' = failed, done' = done,
  }

  /// The upload has arrived, or its tries ended with the store.
  action end = {
    nondet arrived = Set(true, false).oneOf()
    all {
      uploading,
      arrived or closing,
      uploading' = false,
      //goint:mutant an upload is taken to hold more than it began with
      //@model lazy_base
      //@breaks typeOK
      //@- if (arrived) cover else durable
      //@+ if (arrived) cover + 1 else durable
      durable' = if (arrived) cover else durable,
      promised' = if (arrived) max(promised, answer) else promised,
      failed' = if (arrived) failed else true,
      applied' = applied, unsynced' = unsynced, waits' = waits, due' = due, cover' = cover, answer' = answer, closing' = closing, done' = done,
    }
  }

  action close = all {
    not(closing),
    closing' = true,
    applied' = applied, durable' = durable, unsynced' = unsynced, waits' = waits, due' = due, uploading' = uploading, cover' = cover, answer' = answer, promised' = promised, failed' = failed, done' = done,
  }

  /// The loop ends when nothing is left for it to upload.
  action finish = all {
    closing,
    not(done),
    not(uploading),
    //goint:mutant the loop ends with batches that no upload took
    //@model lazy_base
    //@breaks closedDurable
    //@- unsynced == 0 and not(waits)
    //@+ not(waits)
    refuses or (unsynced == 0 and not(waits)),
    done' = true,
    applied' = applied, durable' = durable, unsynced' = unsynced, waits' = waits, due' = due, uploading' = uploading, cover' = cover, answer' = answer, promised' = promised, closing' = closing, failed' = failed,
  }

  action step = any { take, timer, begin, end, close, finish }

  invariant typeOK = durable <= applied and applied <= MaxBatches

  /// Who was told that its batch, or everything before its Sync, is in S3
  /// was told the truth.
  invariant syncDurable = promised <= durable

  /// A store that ended without giving up an upload left nothing behind.
  invariant closedDurable = (done and not(failed)) implies durable == applied
}

/// The loop as it is: holds.
module lazy_base {
  import lazy(MaxBatches = 4, Sticky = true, Joins = false).*
  export lazy.*
}

/// As it was: a Sync behind a group whose upload was given up is answered
/// as if there were nothing to upload.
module lazy_fails {
  import lazy(MaxBatches = 4, Sticky = false, Joins = false).*
  export lazy.*
}

/// What the loop must not do: answer a request that it took during an upload
/// with that upload, which began before the batch of the request was applied.
module lazy_joins_fails {
  import lazy(MaxBatches = 4, Sticky = true, Joins = true).*
  export lazy.*
}
