/// A request that a client sends again after the server restarted.
///
/// A server executes a call, which makes its change durable, and answers
/// then.  A client that gets no answer, because the server went away,
/// sends the call again to the next instance.  For a call that is not
/// idempotent (remove, rename, link, mkdir: here "remove" and "create" of
/// a name) the next instance must not execute it a second time.
///
/// The model compares three servers:
///
///   - one that keeps its replies in memory only and can go away at any
///     step (Crashes): nfs4s3 before it stored replies, when it was killed
///     or when a stop did not wait for the calls in progress;
///   - the same server when it only ever stops after the calls in progress
///     were answered (Stops): --shutdown-timeout;
///   - one that stores the reply of a call in the commit of its change
///     (Persist): nfs4s3 as it is, see docs/ADR/0018.
module replay {
  /// each makes one call at a time, as one session slot does
  const Clients: Set[str]
  /// the names of one directory
  const Names: Set[str]
  /// calls per client
  const MaxCalls: int
  const MaxRestarts: int
  /// the reply of a call that changes the directory is stored with the change
  const Persist: bool
  /// the server may go away at any step
  const Crashes: bool
  /// the server may be stopped once no call is in progress
  const Stops: bool

  type Id = (str, int)
  type Op = { kind: str, name: str }
  type Reply = { id: Id, result: str }
  type Request = { id: Id, op: Op }
  type Stage = { id: Id, op: Op, done: bool, result: str }
  type Client = { calls: int, waiting: bool, op: Op, resend: bool }

  // What stands for nothing: no call has this id.
  pure val NoId: Id = ("", 0)
  pure val NoOp: Op = { kind: "", name: "" }
  pure val NoReply: Reply = { id: NoId, result: "" }
  pure val NoRequest: Request = { id: NoId, op: NoOp }
  pure val NoStage: Stage = { id: NoId, op: NoOp, done: false, result: "" }

  pure val Ops: Set[Op] = tuples(Set("create", "remove"), Names).map(((kind, name)) => { kind: kind, name: name })
  pure val Ids: Set[Id] = tuples(Clients, 1.to(MaxCalls))

  /// the names that exist: durable
  var dir: Set[str]
  /// per client, the stored reply: durable
  var durable: str -> Reply
  /// per client, the last reply: in memory
  var mem: str -> Reply
  /// per client, the call the server is executing
  var stage: str -> Stage
  /// per client, the call on its way to the server
  var request: str -> Request
  /// per client, the reply on its way back
  var reply: str -> Reply
  /// per client, what it is doing
  var client: str -> Client
  /// per call, how often it changed the directory
  var effects: Id -> int
  /// per call, the result its client was given
  var got: Id -> str
  var restarts: int

  action init = all {
    dir' = Set(),
    durable' = Clients.mapBy(k => NoReply),
    mem' = Clients.mapBy(k => NoReply),
    stage' = Clients.mapBy(k => NoStage),
    request' = Clients.mapBy(k => NoRequest),
    reply' = Clients.mapBy(k => NoReply),
    client' = Clients.mapBy(k => { calls: 0, waiting: false, op: NoOp, resend: false }),
    effects' = Ids.mapBy(id => 0),
    got' = Ids.mapBy(id => ""),
    restarts' = 0,
  }

  def currentId(k: str): Id = (k, client.get(k).calls)

  /// What a call finds, and what it leaves.
  def result(op: Op): str =
    if (op.kind == "create") (if (dir.contains(op.name)) "exist" else "ok")
    else (if (dir.contains(op.name)) "ok" else "noent")

  def apply(op: Op): Set[str] =
    if (result(op) != "ok") dir
    else if (op.kind == "create") dir.union(Set(op.name))
    else dir.exclude(Set(op.name))

  // The client

  action call(k: str): bool = {
    nondet op = Ops.oneOf()
    all {
      not(client.get(k).waiting),
      client.get(k).calls < MaxCalls,
      client' = client.set(k, { calls: client.get(k).calls + 1, waiting: true, op: op, resend: false }),
      request' = request.set(k, { id: (k, client.get(k).calls + 1), op: op }),
      dir' = dir, durable' = durable, mem' = mem, stage' = stage, reply' = reply, effects' = effects, got' = got, restarts' = restarts,
    }
  }

  /// After it lost its connection, the client sends the call it waits for
  /// again, as the same call: same session, slot and sequence number.
  action resend(k: str): bool = all {
    client.get(k).waiting,
    client.get(k).resend,
    client' = client.setBy(k, c => { ...c, resend: false }),
    request' = request.set(k, { id: currentId(k), op: client.get(k).op }),
    dir' = dir, durable' = durable, mem' = mem, stage' = stage, reply' = reply, effects' = effects, got' = got, restarts' = restarts,
  }

  action deliver(k: str): bool = {
    val r = reply.get(k)
    val own = client.get(k).waiting and r.id == currentId(k)
    all {
      r != NoReply,
      reply' = reply.set(k, NoReply),
      got' = if (own) got.set(r.id, r.result) else got,
      client' = if (own) client.setBy(k, c => { ...c, waiting: false }) else client,
      dir' = dir, durable' = durable, mem' = mem, stage' = stage, request' = request, effects' = effects, restarts' = restarts,
    }
  }

  // The server

  /// A call the server has the reply of is answered from the cache, as the
  /// reply cache of a session does. Any other is executed.
  action receive(k: str): bool = {
    val q = request.get(k)
    //goint:mutant a call is executed again although its reply is known
    //@model replay_base
    //@breaks effectOnce
    //@- mem.get(k) != NoReply and mem.get(k).id == q.id
    //@+ false
    val cached = mem.get(k) != NoReply and mem.get(k).id == q.id
    all {
      q != NoRequest,
      stage.get(k) == NoStage,
      request' = request.set(k, NoRequest),
      reply' = if (cached) reply.set(k, mem.get(k)) else reply,
      stage' = if (cached) stage else stage.set(k, { id: q.id, op: q.op, done: false, result: "" }),
      dir' = dir, durable' = durable, mem' = mem, client' = client, effects' = effects, got' = got, restarts' = restarts,
    }
  }

  /// The commit: the change is durable, and with Persist so is the reply,
  /// in the same step. A call that changes nothing commits nothing.
  action execute(k: str): bool = {
    val s = stage.get(k)
    val res = result(s.op)
    all {
      s != NoStage,
      not(s.done),
      dir' = apply(s.op),
      //goint:mutant a call that changes nothing is counted as a change
      //@model replay_base
      //@breaks typeOK
      //@- if (res == "ok") effects.setBy(s.id, n => n + 1) else effects,
      //@+ effects.setBy(s.id, n => n - 1),
      effects' = if (res == "ok") effects.setBy(s.id, n => n + 1) else effects,
      mem' = mem.set(k, { id: s.id, result: res }),
      durable' = if (Persist and res == "ok") durable.set(k, { id: s.id, result: res }) else durable,
      stage' = stage.set(k, { ...s, done: true, result: res }),
      request' = request, reply' = reply, client' = client, got' = got, restarts' = restarts,
    }
  }

  action answer(k: str): bool = {
    val s = stage.get(k)
    all {
      s != NoStage,
      s.done,
      reply' = reply.set(k, { id: s.id, result: s.result }),
      stage' = stage.set(k, NoStage),
      dir' = dir, durable' = durable, mem' = mem, request' = request, client' = client, effects' = effects, got' = got, restarts' = restarts,
    }
  }

  /// The next instance knows what was durable.
  action restarted = all {
    restarts < MaxRestarts,
    restarts' = restarts + 1,
    mem' = if (Persist) durable else Clients.mapBy(k => NoReply),
    stage' = Clients.mapBy(k => NoStage),
    request' = Clients.mapBy(k => NoRequest),
    dir' = dir, durable' = durable, effects' = effects, got' = got,
  }

  /// The server goes away at any step. What was on the way is lost.
  action crash = all {
    Crashes,
    restarted,
    reply' = Clients.mapBy(k => NoReply),
    client' = Clients.mapBy(k => { ...client.get(k), resend: client.get(k).waiting }),
  }

  /// The server is stopped: it reads no more calls, and goes when those in
  /// progress were answered. The answers reach their clients.
  action stop = all {
    Stops,
    Clients.forall(k => stage.get(k) == NoStage),
    restarted,
    reply' = reply,
    client' = Clients.mapBy(k => { ...client.get(k), resend: client.get(k).waiting and reply.get(k) == NoReply }),
  }

  action step = any {
    { nondet k = Clients.oneOf() any { call(k), resend(k), deliver(k), receive(k), execute(k), answer(k) } },
    crash,
    stop,
  }

  // What a client may rely on

  invariant typeOK = and {
    dir.subseteq(Names),
    0 <= restarts and restarts <= MaxRestarts,
    Ids.forall(id => effects.get(id) >= 0 and Set("", "ok", "exist", "noent").contains(got.get(id))),
  }

  /// A call changes the directory once at most, however often it is sent.
  invariant effectOnce = Ids.forall(id => effects.get(id) <= 1)

  /// A client is told that its call succeeded exactly when the call made
  /// its change: not "no such file" for the file it removed itself.
  invariant replyMatches = Ids.forall(id => got.get(id) != "" implies ((got.get(id) == "ok") iff (effects.get(id) == 1)))
}

/// A server that stores replies with the changes: holds whatever happens.
module replay_base {
  import replay(
    Clients = Set("a", "b"),
    Names = Set("f"),
    MaxCalls = 2,
    MaxRestarts = 2,
    Persist = true,
    Crashes = true,
    Stops = true,
  ).*
  export replay.*
}

/// Replies in memory only, and a server that is only ever stopped after it
/// answered the calls in progress: holds.
module replay_drain {
  import replay(
    Clients = Set("a", "b"),
    Names = Set("f"),
    MaxCalls = 2,
    MaxRestarts = 2,
    Persist = false,
    Crashes = false,
    Stops = true,
  ).*
  export replay.*
}

/// Replies in memory only, and a server that can go away at any step: a
/// client is told that the file it removed does not exist.
module replay_fails {
  import replay(
    Clients = Set("a", "b"),
    Names = Set("f"),
    MaxCalls = 2,
    MaxRestarts = 2,
    Persist = false,
    Crashes = true,
    Stops = true,
  ).*
  export replay.*
}
