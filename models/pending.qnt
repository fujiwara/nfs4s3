/// What the metadata store says about the commit in progress.
///
/// The store reports since when a commit has been waiting for the object
/// store ("PendingSince").  The health check of the server calls it stuck
/// when that is too long ago, so the value must not say "nothing waits"
/// while something does, and must not make a wait look shorter than it is.
///
/// Two loops handle the groups of commits, and both touch the value:
///
///   - the commit loop takes a group, notes it, applies and uploads it,
///     and hands it to the settle loop.  With a pipeline it then goes on
///     to the next group.  If the upload fails for good it answers the
///     group itself;
///   - the settle loop takes the groups in order, waits until each has
///     arrived, and answers its callers.
///
/// A group is its number, which stands for the time it began: a smaller
/// number began earlier.  The model compares three ways to keep the value:
///
///   "after":  one variable.  The commit loop sets it if it is zero, the
///             settle loop sets it for the group it takes, and whoever
///             answers a group sets it to zero if no group is queued,
///             after the callers were answered: the store as it was;
///   "before": the same, set to zero before the callers are answered;
///   "list":   the groups that were noted and are not over, in order; the
///             value is the first of them: the store as it is.
module pending {
  /// how many groups of commits there are
  const Groups: int
  /// "after", "before" or "list"
  const Variant: str
  /// an upload may fail for good
  const Failures: bool

  type Loop = { g: int, pc: str }

  /// the commit loop: the group it handles and its step
  var cl: Loop
  /// the groups handed to the settle loop
  var queue: List[int]
  /// the settle loop: the group it handles and its step
  var sl: Loop
  /// the variable of "after" and "before"
  var value: int
  /// the list of "list"
  var order: List[int]
  /// the groups that were noted as in progress
  var noted: Set[int]
  /// the groups whose wait for the object store is over
  var over: Set[int]
  /// the groups whose callers were answered
  var answered: Set[int]

  action init = all {
    cl' = { g: 1, pc: "note" },
    queue' = List(),
    sl' = { g: 0, pc: "idle" },
    value' = 0,
    order' = List(),
    noted' = Set(),
    over' = Set(),
    answered' = Set(),
  }

  pure val listed = Variant == "list"
  pure val idle: Loop = { g: 0, pc: "idle" }

  pure def without(s: List[int], g: int): List[int] = s.select(x => x != g)

  /// What the store reports: zero for nothing.
  val reported = if (listed) (if (order == List()) 0 else order.head()) else value

  /// What the one who answers a group does to the value.
  val cleared = if (queue.length() == 0) 0 else value

  pure def following(g: int): Loop = if (g < Groups) { g: g + 1, pc: "note" } else { g: g, pc: "done" }

  /// The commit loop notes the group it took.
  action note = all {
    cl.pc == "note",
    noted' = noted.union(Set(cl.g)),
    //goint:mutant the newest group is reported, not the oldest
    //@model pending_base
    //@breaks notLate
    //@- order.append(cl.g)
    //@+ List(cl.g).concat(order)
    order' = if (listed) order.append(cl.g) else order,
    value' = if (listed) value else if (value == 0) cl.g else value,
    cl' = { ...cl, pc: "upload" },
    queue' = queue, sl' = sl, over' = over, answered' = answered,
  }

  /// It has uploaded the group and hands it on.
  action upload = all {
    cl.pc == "upload",
    queue' = queue.append(cl.g),
    cl' = following(cl.g),
    sl' = sl, value' = value, order' = order, noted' = noted, over' = over, answered' = answered,
  }

  /// The upload failed for good: the commit loop answers the group itself.
  action giveUp = all {
    Failures,
    cl.pc == "upload",
    //goint:mutant a group that was given up is answered while its wait goes on
    //@model pending_base
    //@breaks typeOK
    //@- over' = over.union(Set(cl.g)),
    //@+ over' = over,
    over' = over.union(Set(cl.g)),
    answered' = answered.union(Set(cl.g)),
    order' = if (listed) without(order, cl.g) else order,
    value' = if (listed) value else cleared,
    cl' = following(cl.g),
    queue' = queue, sl' = sl, noted' = noted,
  }

  /// The settle loop takes the next group.
  action take = all {
    sl.pc == "idle",
    queue != List(),
    sl' = { g: queue.head(), pc: "settle" },
    queue' = queue.tail(),
    value' = if (listed) value else queue.head(),
    cl' = cl, order' = order, noted' = noted, over' = over, answered' = answered,
  }

  /// The group has arrived.
  action settle = all {
    sl.pc == "settle",
    over' = over.union(Set(sl.g)),
    sl' = { ...sl, pc: if (Variant == "after") "answer" else "clear" },
    cl' = cl, queue' = queue, value' = value, order' = order, noted' = noted, answered' = answered,
  }

  action clear = all {
    sl.pc == "clear",
    //goint:mutant a group that has arrived stays in the list
    //@model pending_base
    //@breaks quiet
    //@- without(order, sl.g)
    //@+ order
    order' = if (listed) without(order, sl.g) else order,
    value' = if (listed) value else cleared,
    sl' = if (Variant == "after") idle else { ...sl, pc: "answer" },
    cl' = cl, queue' = queue, noted' = noted, over' = over, answered' = answered,
  }

  action answer = all {
    sl.pc == "answer",
    answered' = answered.union(Set(sl.g)),
    sl' = if (Variant == "after") { ...sl, pc: "clear" } else idle,
    cl' = cl, queue' = queue, value' = value, order' = order, noted' = noted, over' = over,
  }

  action step = any { note, upload, giveUp, take, settle, clear, answer }

  invariant typeOK = and {
    1.to(Groups).contains(cl.g), Set("note", "upload", "done").contains(cl.pc),
    0.to(Groups).contains(sl.g), Set("idle", "settle", "clear", "answer").contains(sl.pc),
    0.to(Groups).contains(value),
    noted.subseteq(1.to(Groups)), over.subseteq(noted), answered.subseteq(over),
  }

  /// The groups that wait for the object store.
  val waiting = noted.exclude(over)

  /// While a group waits, the store says that something does.
  invariant shown = waiting != Set() implies reported != 0

  /// The store does not make the wait look shorter than it is: what it
  /// reports began no later than any group that waits.
  invariant notLate = waiting.forall(g => reported != 0 implies reported <= g)

  /// A caller that was answered does not find its own commit in progress.
  invariant answeredIsGone = answered.forall(g => reported != g)

  /// When all is done, nothing is reported.
  invariant quiet = (cl.pc == "done" and sl.pc == "idle" and queue == List()) implies reported == 0
}

/// One variable, set to zero before the callers are answered: while the
/// settle loop ends a group, the next one is being uploaded and the store
/// says that nothing waits.
module pending_before_fails {
  import pending(Groups = 3, Variant = "before", Failures = false).*
  export pending.*
}

/// The store as it is: the groups in progress are kept as a list.
module pending_base {
  import pending(Groups = 3, Variant = "list", Failures = true).*
  export pending.*
}

/// The store as it was: one variable, set to zero after the callers of a
/// group were answered. A caller finds its own commit still in progress.
module pending_fails {
  import pending(Groups = 3, Variant = "after", Failures = false).*
  export pending.*
}
