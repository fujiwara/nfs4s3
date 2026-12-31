/// Taking over the metadata store.
///
/// The store has one writer at a time.  A head object names it.  A process
/// that starts becomes the writer in four steps (sqlitestore.Open):
///
///   1. claim: replace the head with the next generation, with a
///      conditional write, keeping the pointer to the data;
///   2. restore the database from the directory the head points to;
///   3. replicate it into a directory of its own generation;
///   4. publish: point the head at that directory, conditionally again.
///
/// A writer commits by uploading into its directory and looking at the
/// head then: only if the head is still its own does it acknowledge.
///
/// A conditional write can fail without telling whether it was carried
/// out.  The writer then reads the head: its own means that the write
/// arrived, the one it replaced that it did not, and anything else that
/// another process took over (putHead).
///
/// Processes stop at any step and never come back: the next start is
/// another process.
///
/// That look costs every commit a request.  With Seal it is left out for
/// the commits that go into a file whose name the next writer can tell in
/// advance: the files of a directory are numbered, each is created only if
/// it does not exist, and a process that takes over creates the next file
/// itself, empty, before it restores (the seal).  The writer it replaces
/// then fails at its next file.  A commit that goes into the directory
/// some other way, as a snapshot does, still looks at the head.
///
/// CheckFirst is a writer that looks at the head before the upload
/// instead of after it, which is wrong.  NoSeal leaves out the look and
/// does not seal, which is wrong too, and SealBlind seals the file after
/// the last it listed without asking whether that one was created
/// meanwhile.
///
/// With Depth above zero the writer does not wait for one commit before it
/// starts the next: up to Depth files are on their way at a time, and they
/// arrive in any order.  A commit is acknowledged when its file and all
/// files before it are there.  A process that takes over reads the files
/// up to the first that is missing, and seals that one.  AckEarly
/// acknowledges a commit as soon as its own file is there, which is wrong.
///
/// A writer removes the directories of earlier generations.  It leaves
/// their seals: a writer of long ago that wakes up would find its next
/// file free.  DropSeals removes them as well, which is wrong.
///
/// A standby is a process that has not claimed yet and follows the writer:
/// it reads the head, and applies to a database of its own what is in the
/// directory the head points to, again and again.  When it is told to take
/// over it claims and seals as any process, and then, in place of the
/// restore, applies what it has not got yet (Standby = "catchup").  That
/// is only right for the directory it followed: if the head points to
/// another by then, it restores.  Two ways to get it wrong: "stale" takes
/// the database as it was when the standby last looked, without reading
/// the directory after the seal; "any" does not ask which directory it
/// followed, and applies the numbered files of the one the head points to
/// on top of what it has, as if they continued it.
///
/// With Chain a process that takes over does not replicate the database
/// into its directory.  Its directory begins empty, and the head names,
/// besides it, the directories before it, each with the last file that is
/// read from it: the chain.  What the store holds is what the chain and
/// the directory of the writer hold together.  Later the writer puts a
/// snapshot of its database into its directory, and then cuts the chain
/// with a conditional write of the head; only then does it remove the
/// directories that were in it.  RemoveEarly removes them as before, when
/// the writer has started, and CutEarly cuts the chain without a snapshot:
/// both are wrong.
module takeover {
  /// the processes, each of which starts once at most
  const Writers: Set[str]
  const MaxCommits: int
  /// writes of the head whose outcome is not told
  const MaxFaults: int
  const CheckFirst: bool
  /// numbered files and a seal in place of the look at the head
  const Seal: bool
  /// with Seal: the process that takes over does not seal
  const NoSeal: bool
  /// with Seal: it does not notice a file created meanwhile
  const SealBlind: bool
  /// with Seal: old directories are removed with their seals
  const DropSeals: bool
  /// with Seal: files on their way at a time, or 0 for one commit after the other
  const Depth: int
  /// with Depth: a commit does not wait for the files before its own
  const AckEarly: bool
  /// "none", or how a process that followed takes over: "catchup", "stale", "any"
  const Standby: str
  /// with Seal: a new directory continues the ones before it
  const Chain: bool
  /// with Chain: directories of the chain are removed before it is cut
  const RemoveEarly: bool
  /// with Chain: the chain is cut before the directory has a snapshot
  const CutEarly: bool
  /// the writer removes every directory but its own, later ones too
  const RemoveAny: bool

  type Head = { gen: int, writer: str, data: int, chain: Set[(int, int)] }

  /// the head object: generation, writer and where the data is (head is a name of Quint)
  var top: Head
  /// per generation, the commits in its directory
  var dirs: int -> Set[int]
  /// per generation, its numbered files, as pairs of the number and a commit, or 0 for a seal
  var files: int -> Set[(int, int)]
  /// per process, the last file it found in the directory it restores
  var listed: str -> int
  /// per process, how many files it has written into its own
  var wrote: str -> int
  /// per process, the files on their way: number and commit
  var flight: str -> Set[(int, int)]
  /// per process, the numbers of the files it created
  var made: str -> Set[int]
  /// per process, the files that are there and not acknowledged
  var waiting: str -> Set[(int, int)]
  /// per process, its step
  var pc: str -> str
  /// per process, the head it read and replaces
  var seen: str -> Head
  /// per process, the head it wrote, or means to write
  var mine: str -> Head
  /// per process, its database: the commits it has
  var db: str -> Set[int]
  /// per process, the directory it follows before it claims, or 0
  var follows: str -> int
  /// per process, whether its directory has a snapshot of its database
  var snap: str -> bool
  /// per process, the commit it has not acknowledged yet
  var pending: str -> int
  /// the commits that were acknowledged
  var acked: Set[int]
  /// the number of commits that were begun
  var commits: int
  var faults: int

  val Gens = 0.to(Writers.size() + MaxFaults)
  pure val NoHead: Head = { gen: 0, writer: "none", data: 0, chain: Set() }

  action init = all {
    top' = NoHead,
    dirs' = Gens.mapBy(g => Set()),
    files' = Gens.mapBy(g => Set()),
    listed' = Writers.mapBy(w => 0),
    wrote' = Writers.mapBy(w => 0),
    flight' = Writers.mapBy(w => Set()),
    made' = Writers.mapBy(w => Set()),
    waiting' = Writers.mapBy(w => Set()),
    pc' = Writers.mapBy(w => "new"),
    seen' = Writers.mapBy(w => NoHead),
    mine' = Writers.mapBy(w => NoHead),
    db' = Writers.mapBy(w => Set()),
    follows' = Writers.mapBy(w => 0),
    snap' = Writers.mapBy(w => false),
    pending' = Writers.mapBy(w => 0),
    acked' = Set(),
    commits' = 0,
    faults' = 0,
  }

  /// A conditional write of the head: it is carried out or refused, and w is
  /// told; or it is carried out or not, and w is not told which.
  action writeHead(w: str, old: Head, new: Head, done: str, refused: str, unknown: str): bool = {
    nondet how = Set("told", "replyLost", "requestLost").oneOf()
    all {
      how != "told" implies faults < MaxFaults,
      how == "replyLost" implies top == old,
      //goint:mutant the head is written without a condition
      //@model takeover_base
      //@breaks ownGeneration, generationGrows
      //@- top' = if (how != "requestLost" and top == old) new else top,
      //@- pc' = pc.set(w, if (how != "told") unknown else if (top == old) done else refused),
      //@+ top' = if (how != "requestLost") new else top,
      //@+ pc' = pc.set(w, if (how != "told") unknown else done),
      top' = if (how != "requestLost" and top == old) new else top,
      pc' = pc.set(w, if (how != "told") unknown else if (top == old) done else refused),
      faults' = if (how == "told") faults else faults + 1,
    }
  }

  /// What became of a write whose outcome was not told.
  action resolve(w: str, old: Head, new: Head, done: str, again: str, refused: str): bool = all {
    pc' = pc.set(w, if (top == new) done else if (top == old) again else refused),
    top' = top,
    faults' = faults,
  }

  pure val afterClaim = if (Seal and not(NoSeal)) "list" else "restore"

  action readHead(w: str): bool = all {
    Set("new", "claim-read").contains(pc.get(w)),
    seen' = seen.set(w, top),
    mine' = mine.set(w, { gen: top.gen + 1, writer: w, data: top.data, chain: top.chain }),
    pc' = pc.set(w, "claim"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  action claim(w: str): bool = all {
    pc.get(w) == "claim",
    writeHead(w, seen.get(w), mine.get(w), afterClaim, "claim-read", "claim-resolve"),
    dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits,
  }

  action claimResolve(w: str): bool = all {
    pc.get(w) == "claim-resolve",
    resolve(w, seen.get(w), mine.get(w), afterClaim, "claim", "claim-read"),
    dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits,
  }

  def numbers(g: int): Set[int] = files.get(g).map(f => f._1)
  def real(g: int): Set[int] = files.get(g).filter(x => x._2 != 0).map(f => f._1)
  /// The last file with a commit before one is missing.
  def last(g: int): int =
    0.to(MaxCommits + 1)
      .filter(n => 1.to(n).subseteq(real(g)) and not(real(g).contains(n + 1)))
      .fold(0, (a, b) => if (b > a) b else a)
  def increments(g: int): Set[int] =
    files.get(g).filter(x => x._2 != 0 and x._1 <= last(g)).map(f => f._2)
  def commitsOf(g: int): Set[int] = dirs.get(g).union(increments(g))
  def link(l: (int, int)): Set[int] =
    dirs.get(l._1).union(files.get(l._1).filter(x => x._2 != 0 and x._1 <= l._2).map(f => f._2))
  /// What the store holds for a head: its directory and its chain.
  def holds(h: Head): Set[int] = commitsOf(h.data).union(h.chain.map(l => link(l)).flatten())
  pure def chainGens(h: Head): Set[int] = h.chain.map(l => l._1)

  action list(w: str): bool = {
    val g = mine.get(w).data
    all {
      pc.get(w) == "list",
      listed' = listed.set(w, last(g)),
      pc' = pc.set(w, if (files.get(g).contains((last(g) + 1, 0))) "restore" else "seal"),
      top' = top, dirs' = dirs, files' = files, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  action putSeal(w: str): bool = {
    val g = mine.get(w).data
    val n = listed.get(w) + 1
    val free = not(numbers(g).contains(n))
    all {
      pc.get(w) == "seal",
      files' = if (free) files.setBy(g, s => s.union(Set((n, 0)))) else files,
      pc' = pc.set(w, if (free or SealBlind) "restore" else "list"),
      top' = top, dirs' = dirs, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  /// A standby looks at the head and takes up the directory it points to.
  action look(w: str): bool = all {
    Standby != "none",
    pc.get(w) == "new",
    top.data != 0,
    follows.get(w) != top.data,
    follows' = follows.set(w, top.data),
    db' = db.set(w, if (Chain and chainGens(top).contains(follows.get(w))) db.get(w) else Set()),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, pc' = pc, seen' = seen, mine' = mine, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  /// It applies what is in that directory by now.
  action follow(w: str): bool = all {
    Standby != "none",
    pc.get(w) == "new",
    follows.get(w) != 0,
    db' = db.setBy(w, d => d.union(if (top.data == follows.get(w)) holds(top) else commitsOf(follows.get(w)))),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, pc' = pc, seen' = seen, mine' = mine, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  /// The head as the process restores it: with the directory it sealed as
  /// the last link, read up to the file before the seal.
  def sealed(w: str): Head =
    if (Chain and mine.get(w).data != 0)
      { ...mine.get(w), chain: mine.get(w).chain.union(Set((mine.get(w).data, listed.get(w)))) }
    else mine.get(w)

  def restored(w: str): Set[int] = {
    val g = mine.get(w).data
    val everything = holds(sealed(w))
    if (follows.get(w) == 0 or Standby == "none") everything
    else if (Standby == "any") db.get(w).union(increments(g))
    else if (follows.get(w) != g and not(Chain and chainGens(mine.get(w)).contains(follows.get(w)))) everything
    else if (Standby == "stale") db.get(w)
    else db.get(w).union(everything)
  }

  action restore(w: str): bool = all {
    pc.get(w) == "restore",
    db' = db.set(w, restored(w)),
    pc' = pc.set(w, "replicate"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  action replicate(w: str): bool = all {
    pc.get(w) == "replicate",
    dirs' = if (Chain) dirs else dirs.set(mine.get(w).gen, db.get(w)),
    seen' = seen.set(w, mine.get(w)),
    mine' = mine.set(w, { ...sealed(w), data: mine.get(w).gen }),
    pc' = pc.set(w, "publish"),
    top' = top, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  action publish(w: str): bool = all {
    pc.get(w) == "publish",
    writeHead(w, seen.get(w), mine.get(w), "serving", "fenced", "publish-resolve"),
    dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits,
  }

  action publishResolve(w: str): bool = all {
    pc.get(w) == "publish-resolve",
    resolve(w, seen.get(w), mine.get(w), "serving", "publish", "fenced"),
    dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits,
  }

  action begin(w: str): bool = all {
    Depth == 0,
    pc.get(w) == "serving",
    //goint:mutant a writer begins a commit beyond the bound of the model
    //@model takeover_base
    //@breaks typeOK
    //@- commits < MaxCommits,
    //@+ commits <= MaxCommits,
    commits < MaxCommits,
    commits' = commits + 1,
    pending' = pending.set(w, commits + 1),
    pc' = pc.set(w, if (CheckFirst) "check" else "upload"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, acked' = acked, faults' = faults,
  }

  /// Not into a numbered file: the writer looks at the head afterwards.
  action upload(w: str): bool = all {
    pc.get(w) == "upload",
    db' = db.setBy(w, d => d.union(Set(pending.get(w)))),
    dirs' = dirs.setBy(mine.get(w).gen, d => d.union(Set(pending.get(w)))),
    pc' = pc.set(w, if (CheckFirst) "ack" else "check"),
    top' = top, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  /// Into the next numbered file, which is created only if it does not exist.
  action uploadFile(w: str): bool = {
    val g = mine.get(w).gen
    val n = wrote.get(w) + 1
    val free = not(numbers(g).contains(n))
    all {
      Seal,
      pc.get(w) == "upload",
      files' = if (free) files.setBy(g, s => s.union(Set((n, pending.get(w))))) else files,
      wrote' = if (free) wrote.set(w, n) else wrote,
      db' = if (free) db.setBy(w, d => d.union(Set(pending.get(w)))) else db,
      pc' = pc.set(w, if (free) "ack" else "fenced"),
      top' = top, dirs' = dirs, listed' = listed, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  /// A writer that finds the head replaced stops for good.
  action check(w: str): bool = all {
    pc.get(w) == "check",
    pc' = pc.set(w, if (top != mine.get(w)) "fenced" else if (CheckFirst) "upload" else "ack"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  action ack(w: str): bool = all {
    pc.get(w) == "ack",
    acked' = acked.union(Set(pending.get(w))),
    pc' = pc.set(w, "serving"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, commits' = commits, faults' = faults,
  }

  action start(w: str): bool = all {
    Depth > 0,
    pc.get(w) == "serving",
    commits < MaxCommits,
    flight.get(w).size() < Depth,
    commits' = commits + 1,
    wrote' = wrote.setBy(w, n => n + 1),
    flight' = flight.setBy(w, s => s.union(Set((wrote.get(w) + 1, commits + 1)))),
    db' = db.setBy(w, d => d.union(Set(commits + 1))),
    top' = top, dirs' = dirs, files' = files, listed' = listed, made' = made, waiting' = waiting, pc' = pc, seen' = seen, mine' = mine, follows' = follows, snap' = snap, pending' = pending, acked' = acked, faults' = faults,
  }

  action create(w: str): bool = {
    nondet f = flight.get(w).oneOf()
    val g = mine.get(w).gen
    val free = not(numbers(g).contains(f._1))
    all {
      pc.get(w) == "serving",
      files' = if (free) files.setBy(g, s => s.union(Set(f))) else files,
      flight' = if (free) flight.setBy(w, s => s.exclude(Set(f))) else flight,
      made' = if (free) made.setBy(w, s => s.union(Set(f._1))) else made,
      waiting' = if (free) waiting.setBy(w, s => s.union(Set(f))) else waiting,
      pc' = if (free) pc else pc.set(w, "fenced"),
      top' = top, dirs' = dirs, listed' = listed, wrote' = wrote, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  action acknowledge(w: str): bool = {
    nondet f = waiting.get(w).oneOf()
    all {
      pc.get(w) == "serving",
      AckEarly or 1.to(f._1).subseteq(made.get(w)),
      acked' = acked.union(Set(f._2)),
      waiting' = waiting.setBy(w, s => s.exclude(Set(f))),
      top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, pc' = pc, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, commits' = commits, faults' = faults,
    }
  }

  /// The writer puts a snapshot of its database into its directory.
  action snapshot(w: str): bool = all {
    Chain,
    pc.get(w) == "serving",
    not(snap.get(w)),
    dirs' = dirs.set(mine.get(w).gen, db.get(w)),
    snap' = snap.set(w, true),
    top' = top, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, pc' = pc, seen' = seen, mine' = mine, db' = db, follows' = follows, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  /// Then the head need not name the other directories.
  action cut(w: str): bool = {
    val own = top == mine.get(w)
    all {
      Chain,
      pc.get(w) == "serving",
      mine.get(w).chain != Set(),
      snap.get(w) or CutEarly,
      top' = if (own) { ...top, chain: Set() } else top,
      mine' = if (own) mine.set(w, { ...mine.get(w), chain: Set() }) else mine,
      pc' = if (own) pc else pc.set(w, "fenced"),
      dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  /// The writer removes what earlier generations left.
  action remove(w: str): bool = {
    nondet g = Gens.oneOf()
    all {
      pc.get(w) == "serving",
      g < mine.get(w).gen or (RemoveAny and g != mine.get(w).gen),
      RemoveEarly or not(chainGens(mine.get(w)).contains(g)),
      dirs' = dirs.set(g, Set()),
      files' = files.setBy(g, s => if (DropSeals) Set() else s.filter(f => f._2 == 0)),
      top' = top, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, pc' = pc, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
    }
  }

  action stop(w: str): bool = all {
    not(Set("new", "fenced", "stopped").contains(pc.get(w))),
    pc' = pc.set(w, "stopped"),
    top' = top, dirs' = dirs, files' = files, listed' = listed, wrote' = wrote, flight' = flight, made' = made, waiting' = waiting, seen' = seen, mine' = mine, db' = db, follows' = follows, snap' = snap, pending' = pending, acked' = acked, commits' = commits, faults' = faults,
  }

  action step = {
    nondet w = Writers.oneOf()
    any {
      readHead(w), claim(w), claimResolve(w),
      list(w), putSeal(w),
      look(w), follow(w),
      restore(w), replicate(w),
      publish(w), publishResolve(w),
      begin(w), upload(w), uploadFile(w), check(w), ack(w),
      start(w), create(w), acknowledge(w),
      snapshot(w), cut(w),
      remove(w),
      stop(w),
    }
  }

  invariant typeOK = and {
    Gens.contains(top.gen),
    Gens.contains(top.data),
    Gens.forall(g => dirs.get(g).subseteq(1.to(MaxCommits))),
    Gens.forall(g => files.get(g).forall(f => 1 <= f._1 and f._1 <= MaxCommits + 1 and 0 <= f._2 and f._2 <= MaxCommits)),
    acked.subseteq(1.to(MaxCommits)),
    0 <= commits and commits <= MaxCommits,
    0 <= faults and faults <= MaxFaults,
  }

  /// What was acknowledged is in the directory that the head points to, or
  /// in its chain: the next writer finds it.
  invariant ackedDurable = acked.subseteq(holds(top))

  pure val owning = Set("list", "seal", "restore", "replicate", "publish", "publish-resolve", "serving", "upload", "check", "ack")

  /// A process that goes on after a write of the head did write the head it
  /// takes for its own: no generation has two owners. So two processes never
  /// both take themselves for the writer of one head.
  invariant ownGeneration = Writers.forall(v => Writers.forall(w =>
    (v != w and owning.contains(pc.get(v)) and owning.contains(pc.get(w))) implies mine.get(v).gen != mine.get(w).gen))

  /// The generation of the head never goes back.
  temporal generationGrows = always((next(top.gen) >= top.gen).orKeep(top))
}

/// A standby that does not ask whether the head still points to the directory
/// it followed: another writer started meanwhile, and what that one began its
/// directory with is not in the numbered files the standby applies.
module takeover_any_fails {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "any",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// A seal after the last file that was listed, although the writer created
/// that file meanwhile: its next file is free.
module takeover_blind_fails {
  import takeover(
    Writers = Set("w1", "w2"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = true,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// Every commit looks at the head after its upload, as before ADR 0022 and as
/// still for what is not uploaded as a numbered file: holds with processes that
/// stop at any step and writes of the head whose outcome is not told.
module takeover_base {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 2,
    CheckFirst = false,
    Seal = false,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// A new directory continues the ones before it, and the chain is cut after
/// a snapshot: holds.
module takeover_chain {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 1,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = true,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The chain is cut before the directory of the writer has a snapshot.
module takeover_chain_cut_fails {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = true,
    RemoveEarly = false,
    CutEarly = true,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The same with two commits on their way at a time: holds.
module takeover_chain_pipeline {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 2,
    AckEarly = false,
    Standby = "none",
    Chain = true,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The directories of the chain are removed when the writer has started, as
/// they were without a chain: they hold what its own directory does not.
module takeover_chain_remove_fails {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = true,
    RemoveEarly = true,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The same with processes that follow before they take over: holds.
module takeover_chain_standby {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "catchup",
    Chain = true,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The seal goes when the directory is removed: a writer that was replaced
/// long ago finds its next file free and acknowledges what no one reads.
module takeover_dropseal_fails {
  import takeover(
    Writers = Set("w1", "w2"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = true,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// A commit acknowledged before the files in front of its own are there: the
/// process that takes over reads up to the missing file and not beyond.
module takeover_early_fails {
  import takeover(
    Writers = Set("w1", "w2"),
    MaxCommits = 3,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 2,
    AckEarly = true,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// A writer that looks at the head before it uploads: the next writer has
/// restored by then, and what is acknowledged is in no directory it reads.
module takeover_fails {
  import takeover(
    Writers = Set("w1", "w2"),
    MaxCommits = 1,
    MaxFaults = 0,
    CheckFirst = true,
    Seal = false,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// No look at the head and no seal: a writer that was replaced goes on
/// acknowledging what the next writer has not restored.
module takeover_noseal_fails {
  import takeover(
    Writers = Set("w1", "w2"),
    MaxCommits = 1,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = true,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// Two commits on their way at a time: holds.
module takeover_pipeline {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 3,
    MaxFaults = 1,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 2,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The writer removes every directory but its own: also that of a process that
/// claimed the store after it and is the writer by now.
module takeover_removeany_fails {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = true,
  ).*
  export takeover.*
}

/// The store as it is: a process that takes over seals the directory it
/// restores, and a commit into a numbered file is acknowledged without a look
/// at the head.
module takeover_seal {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 1,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "none",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// A standby that takes its database as it was when it last looked: what the
/// writer acknowledged between that and the seal is gone.
module takeover_stale_fails {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "stale",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// Processes that follow the writer before they take over, and then apply
/// what they have not got, after the seal: holds.
module takeover_standby {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 1,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 0,
    AckEarly = false,
    Standby = "catchup",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}

/// The same with two commits on their way at a time: holds.
module takeover_standby_pipeline {
  import takeover(
    Writers = Set("w1", "w2", "w3"),
    MaxCommits = 2,
    MaxFaults = 0,
    CheckFirst = false,
    Seal = true,
    NoSeal = false,
    SealBlind = false,
    DropSeals = false,
    Depth = 2,
    AckEarly = false,
    Standby = "catchup",
    Chain = false,
    RemoveEarly = false,
    CutEarly = false,
    RemoveAny = false,
  ).*
  export takeover.*
}
