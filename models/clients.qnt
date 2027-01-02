/// The records of the clients against expiry, the grace period and
/// restarts.
///
/// The opens and locks of the clients are in memory.  After a restart the
/// server lets the clients that it has a record of take back what they
/// held (reclaim) for a grace period, in which nobody gets anything new.
/// Only the name of a client is recorded, not what it held: a reclaim is
/// granted to whoever has a record.
///
/// So the record of a client says: this client may hold something that
/// nobody else was given since.  It must be gone, in S3, before the server
/// gives to another what the client held (RFC 8881, 8.4.3).  The state of
/// a client is discarded when its lease runs out, and when it does not
/// come back in the grace period.
///
/// The model has one lock.  A client holds it, or held it and has yet to
/// learn what became of it (stale): then it tries to reclaim when it
/// reaches a server, and learns from the answer.  A client that is told
/// no gives up; that is what an application sees as a lost lock.
///
/// Gate: nothing new is granted while the record of a client whose state
/// was discarded may still be there.  Without it, as nfs4s3 was, the
/// record was deleted after the state table was unlocked, and another
/// client could be given the lock, and answered, before the deletion had
/// arrived.
///
/// RecordAt: when the record of a client is written.  "session", as
/// nfs4s3 was: when the client makes its first session.  "complete": when
/// it says that it has nothing more to reclaim, which a client does after
/// its reclaims and before it asks for anything new; a client that has
/// reclaimed something keeps the record it has.  With "session" a client
/// that lost the lock is recorded anew before it has learned so, and a
/// restart at that moment lets it reclaim.
///
/// Not in the model: time.  A client whose lease ran out stops using what
/// it holds by its own clock; here it is stale from the moment the server
/// discards it.  And that the deletion of a record does happen in the end.
module clients {
  const Clients: Set[str]
  const MaxCrashes: int
  const MaxExpiries: int
  /// grant nothing new while a record is to be deleted
  const Gate: bool
  /// "session" or "complete"
  const RecordAt: str

  /// Nobody holds the lock.
  pure val Nobody = ""

  /// the clients with a record: in S3
  var record: Set[str]
  /// the clients with a session: in memory, as all below but claim and passed
  var confirmed: Set[str]
  /// those of them that have nothing more to reclaim
  var complete: Set[str]
  /// those of them that took something back
  var reclaimed: Set[str]
  /// who holds the lock, as the server knows
  var holder: str
  var grace: bool
  /// the clients that may reclaim in this grace period
  var reclaimable: Set[str]
  /// the clients whose state was discarded and whose record may be there
  var forgetting: Set[str]
  /// per client: "none", "holds" or "stale"
  var claim: str -> str
  /// per client: another was given the lock since it held it
  var passed: str -> bool
  var crashes: int
  var expiries: int

  action init = all {
    record' = Set(), confirmed' = Set(), complete' = Set(), reclaimed' = Set(), holder' = Nobody,
    grace' = false, reclaimable' = Set(), forgetting' = Set(),
    claim' = Clients.mapBy(c => "none"), passed' = Clients.mapBy(c => false),
    crashes' = 0, expiries' = 0,
  }

  /// The record a client should have, as the server decides when it writes.
  def wanted(c: str): bool = or {
    reclaimable.contains(c),
    if (RecordAt == "session") confirmed.contains(c) else complete.union(reclaimed).contains(c),
  }

  /// The others that held the lock before: it was given away since.
  def passedBy(c: str): str -> bool =
    Clients.mapBy(d => if (d != c and claim.get(d) == "stale") true else passed.get(d))

  /// A client makes a session.
  action connect(c: str): bool = all {
    not(confirmed.contains(c)),
    confirmed' = confirmed.union(Set(c)),
    record' = if (RecordAt == "session") record.union(Set(c)) else record,
    complete' = complete, reclaimed' = reclaimed, holder' = holder, grace' = grace, reclaimable' = reclaimable, forgetting' = forgetting, claim' = claim, passed' = passed, crashes' = crashes, expiries' = expiries,
  }

  /// A client tries to take back the lock, and learns from the answer.
  action reclaim(c: str): bool = {
    val granted = grace and reclaimable.contains(c) and holder == Nobody
    //goint:answer granted
    all {
      confirmed.exclude(complete).contains(c),
      claim.get(c) == "stale",
      holder' = if (granted) c else holder,
      reclaimed' = if (granted) reclaimed.union(Set(c)) else reclaimed,
      claim' = claim.set(c, if (granted) "holds" else "none"),
      passed' = if (granted) passedBy(c) else passed.set(c, false),
      record' = record, confirmed' = confirmed, complete' = complete, grace' = grace, reclaimable' = reclaimable, forgetting' = forgetting, crashes' = crashes, expiries' = expiries,
    }
  }

  /// A client says that it has nothing more to reclaim. When it was the
  /// last one that could, the grace period ends.
  action finish(c: str): bool = all {
    confirmed.exclude(complete).contains(c),
    claim.get(c) != "stale",
    complete' = complete.union(Set(c)),
    //goint:mutant a client that is complete gets no record
    //@model clients_base
    //@breaks recorded
    //@- if (RecordAt == "complete") record.union(Set(c)) else record
    //@+ record
    record' = if (RecordAt == "complete") record.union(Set(c)) else record,
    reclaimable' = reclaimable.exclude(Set(c)),
    grace' = (grace and reclaimable.exclude(Set(c)) != Set()),
    confirmed' = confirmed, reclaimed' = reclaimed, holder' = holder, forgetting' = forgetting, claim' = claim, passed' = passed, crashes' = crashes, expiries' = expiries,
  }

  /// The time of the grace period is up: the clients that did not come
  /// back lose their state.
  action graceEnd = all {
    grace,
    grace' = false,
    reclaimable' = Set(),
    forgetting' = forgetting.union(reclaimable),
    record' = record, confirmed' = confirmed, complete' = complete, reclaimed' = reclaimed, holder' = holder, claim' = claim, passed' = passed, crashes' = crashes, expiries' = expiries,
  }

  /// A client is given the lock.
  action lock(c: str): bool = all {
    confirmed.contains(c),
    //goint:refuses the client has not said that it has nothing more to reclaim
    complete.contains(c),
    //goint:refuses the grace period
    not(grace),
    Gate implies forgetting == Set(),
    claim.get(c) == "none",
    //goint:mutant the lock is given while another holds it
    //@model clients_base
    //@breaks oneHolder
    //@- holder == Nobody,
    //@+ true,
    //goint:refuses another client holds the lock
    holder == Nobody,
    holder' = c,
    claim' = claim.set(c, "holds"),
    passed' = passedBy(c),
    record' = record, confirmed' = confirmed, complete' = complete, reclaimed' = reclaimed, grace' = grace, reclaimable' = reclaimable, forgetting' = forgetting, crashes' = crashes, expiries' = expiries,
  }

  action unlock(c: str): bool = all {
    holder == c,
    claim.get(c) == "holds",
    holder' = Nobody,
    claim' = claim.set(c, "none"),
    record' = record, confirmed' = confirmed, complete' = complete, reclaimed' = reclaimed, grace' = grace, reclaimable' = reclaimable, forgetting' = forgetting, passed' = passed, crashes' = crashes, expiries' = expiries,
  }

  /// The lease of a client runs out: its state goes, in memory.
  action expire(c: str): bool = all {
    confirmed.contains(c),
    expiries < MaxExpiries,
    expiries' = expiries + 1,
    confirmed' = confirmed.exclude(Set(c)),
    //goint:mutant a client without a session still counts as complete
    //@model clients_base
    //@breaks typeOK
    //@- complete' = complete.exclude(Set(c)),
    //@+ complete' = complete,
    complete' = complete.exclude(Set(c)),
    reclaimed' = reclaimed.exclude(Set(c)),
    holder' = if (holder == c) Nobody else holder,
    claim' = claim.setBy(c, s => if (s == "holds") "stale" else s),
    forgetting' = forgetting.union(Set(c)),
    record' = record, grace' = grace, reclaimable' = reclaimable, passed' = passed, crashes' = crashes,
  }

  /// The record of a client is made what it should be, and that is in S3.
  action forget(c: str): bool = all {
    forgetting.contains(c),
    forgetting' = forgetting.exclude(Set(c)),
    record' = if (wanted(c)) record else record.exclude(Set(c)),
    confirmed' = confirmed, complete' = complete, reclaimed' = reclaimed, holder' = holder, grace' = grace, reclaimable' = reclaimable, claim' = claim, passed' = passed, crashes' = crashes, expiries' = expiries,
  }

  /// The server goes away and the next one starts with the records.
  action crash = all {
    crashes < MaxCrashes,
    crashes' = crashes + 1,
    confirmed' = Set(),
    complete' = Set(),
    reclaimed' = Set(),
    holder' = Nobody,
    forgetting' = Set(),
    grace' = (record != Set()),
    reclaimable' = record,
    claim' = Clients.mapBy(c => if (claim.get(c) == "holds") "stale" else claim.get(c)),
    record' = record, passed' = passed, expiries' = expiries,
  }

  action step = any {
    { nondet c = Clients.oneOf() any { connect(c), reclaim(c), finish(c), lock(c), unlock(c), expire(c), forget(c) } },
    graceEnd,
    crash,
  }

  /// The steps for a test of the server. The server answers no request
  /// while the record of a client is to be deleted: a request waits for
  /// that, whatever it asks for. So a test can make a client do something
  /// only when no record is.
  action historyInit = init

  action historyStep = any {
    all {
      forgetting == Set(),
      { nondet c = Clients.oneOf() any { connect(c), reclaim(c), finish(c), lock(c), unlock(c) } },
    },
    { nondet c = Clients.oneOf() any { expire(c), forget(c) } },
    graceEnd,
    crash,
  }

  invariant typeOK = and {
    record.subseteq(Clients),
    complete.subseteq(confirmed),
    confirmed.subseteq(Clients),
    Clients.union(Set(Nobody)).contains(holder),
    Clients.forall(c => Set("none", "holds", "stale").contains(claim.get(c))),
  }

  /// One client at most holds the lock, and the server knows which.
  invariant oneHolder = Clients.forall(c => claim.get(c) == "holds" implies holder == c)

  /// A client that holds the lock has held it without a break: nobody else
  /// was given it in between. A client that lost it was told.
  invariant unbroken = Clients.forall(c => claim.get(c) == "holds" implies not(passed.get(c)))

  /// A client that holds the lock can take it back after a restart.
  invariant recorded = Clients.forall(c => claim.get(c) == "holds" implies record.contains(c))
}

/// The server as it is: holds.
module clients_base {
  import clients(
    Clients = Set("a", "b"),
    MaxCrashes = 3,
    MaxExpiries = 2,
    Gate = true,
    RecordAt = "complete",
  ).*
  export clients.*
}

/// Without the gate: the lease of a client runs out, another is given the
/// lock before the record is deleted, and after a restart the first takes
/// the lock back.
module clients_fails {
  import clients(
    Clients = Set("a", "b"),
    MaxCrashes = 3,
    MaxExpiries = 2,
    Gate = false,
    RecordAt = "complete",
  ).*
  export clients.*
}

/// The same without an expiry: a client does not come back in the grace
/// period, and its record is still there when another is given the lock.
module clients_grace_fails {
  import clients(
    Clients = Set("a", "b"),
    MaxCrashes = 3,
    MaxExpiries = 0,
    Gate = false,
    RecordAt = "complete",
  ).*
  export clients.*
}

/// With the gate, and the record written when a client makes its session,
/// as it was: a client that lost the lock is recorded anew before it has
/// learned so.
module clients_session_fails {
  import clients(
    Clients = Set("a", "b"),
    MaxCrashes = 3,
    MaxExpiries = 2,
    Gate = true,
    RecordAt = "session",
  ).*
  export clients.*
}
