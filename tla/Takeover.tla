------------------------------ MODULE Takeover ------------------------------
(***************************************************************************)
(* Taking over the metadata store.                                         *)
(*                                                                         *)
(* The store has one writer at a time.  A head object names it.  A process *)
(* that starts becomes the writer in four steps (sqlitestore.Open):        *)
(*                                                                         *)
(*   1. claim: replace the head with the next generation, with a           *)
(*      conditional write, keeping the pointer to the data;                *)
(*   2. restore the database from the directory the head points to;        *)
(*   3. replicate it into a directory of its own generation;               *)
(*   4. publish: point the head at that directory, conditionally again.    *)
(*                                                                         *)
(* A writer commits by uploading into its directory and looking at the     *)
(* head then: only if the head is still its own does it acknowledge.       *)
(*                                                                         *)
(* A conditional write can fail without telling whether it was carried     *)
(* out.  The writer then reads the head: its own means that the write      *)
(* arrived, the one it replaced that it did not, and anything else that    *)
(* another process took over (putHead).                                    *)
(*                                                                         *)
(* Processes stop at any step and never come back: the next start is       *)
(* another process.                                                        *)
(*                                                                         *)
(* That look costs every commit a request.  With Seal it is left out for   *)
(* the commits that go into a file whose name the next writer can tell in  *)
(* advance: the files of a directory are numbered, each is created only if *)
(* it does not exist, and a process that takes over creates the next file  *)
(* itself, empty, before it restores (the seal).  The writer it replaces   *)
(* then fails at its next file.  A commit that goes into the directory     *)
(* some other way, as a snapshot does, still looks at the head.            *)
(*                                                                         *)
(* CheckFirst is a writer that looks at the head before the upload         *)
(* instead of after it, which is wrong.  NoSeal leaves out the look and    *)
(* does not seal, which is wrong too, and SealBlind seals the file after   *)
(* the last it listed without asking whether that one was created          *)
(* meanwhile.                                                              *)
(*                                                                         *)
(* With Depth above zero the writer does not wait for one commit before it *)
(* starts the next: up to Depth files are on their way at a time, and they *)
(* arrive in any order.  A commit is acknowledged when its file and all    *)
(* files before it are there.  A process that takes over reads the files   *)
(* up to the first that is missing, and seals that one.  AckEarly          *)
(* acknowledges a commit as soon as its own file is there, which is wrong. *)
(*                                                                         *)
(* A writer removes the directories of earlier generations.  It leaves     *)
(* their seals: a writer of long ago that wakes up would find its next     *)
(* file free.  DropSeals removes them as well, which is wrong.             *)
(*                                                                         *)
(* A standby is a process that has not claimed yet and follows the writer: *)
(* it reads the head, and applies to a database of its own what is in the  *)
(* directory the head points to, again and again.  When it is told to take *)
(* over it claims and seals as any process, and then, in place of the      *)
(* restore, applies what it has not got yet (Standby = "catchup").  That   *)
(* is only right for the directory it followed: if the head points to      *)
(* another by then, it restores.  Two ways to get it wrong: "stale" takes  *)
(* the database as it was when the standby last looked, without reading    *)
(* the directory after the seal; "any" does not ask which directory it     *)
(* followed, and applies the numbered files of the one the head points to  *)
(* on top of what it has, as if they continued it.                         *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Writers,      \* the processes, each of which starts once at most
          MaxCommits,
          MaxFaults,    \* writes of the head whose outcome is not told
          CheckFirst,
          Seal,         \* numbered files and a seal in place of the look at the head
          NoSeal,       \* with Seal: the process that takes over does not seal
          SealBlind,    \* with Seal: it does not notice a file created meanwhile
          DropSeals,    \* with Seal: old directories are removed with their seals
          Depth,        \* with Seal: files on their way at a time, or 0 for one commit after the other
          AckEarly,     \* with Depth: a commit does not wait for the files before its own
          Standby,      \* "none", or how a process that followed takes over: "catchup", "stale", "any"
          None

VARIABLES head,      \* the head object: generation, writer and where the data is
          dirs,      \* per generation, the commits in its directory
          files,     \* per generation, its numbered files, as pairs of the number
                     \* and a commit, or 0 for a seal
          listed,    \* per process, the last file it found in the directory it restores
          wrote,     \* per process, how many files it has written into its own
          flight,    \* per process, the files on their way: number and commit
          made,      \* per process, the numbers of the files it created
          waiting,   \* per process, the files that are there and not acknowledged
          pc,        \* per process, its step
          seen,      \* per process, the head it read and replaces
          mine,      \* per process, the head it wrote, or means to write
          db,        \* per process, its database: the commits it has
          follows,   \* per process, the directory it follows before it claims, or 0
          pending,   \* per process, the commit it has not acknowledged yet
          acked,     \* the commits that were acknowledged
          commits,   \* the number of commits that were begun
          faults

vars == <<head, dirs, files, listed, wrote, flight, made, waiting, pc, seen, mine, db, follows, pending, acked, commits, faults>>

\* A process claims once, and once more for every claim that arrived without
\* its knowing and was replaced by another before it looked.
Gens == 0..(Cardinality(Writers) + MaxFaults)
NoHead == [gen |-> 0, writer |-> None, data |-> 0]
Heads == [gen : Gens, writer : Writers \cup {None}, data : Gens]

Init ==
    /\ head = NoHead
    /\ dirs = [g \in Gens |-> {}]
    /\ files = [g \in Gens |-> {}]
    /\ listed = [w \in Writers |-> 0]
    /\ wrote = [w \in Writers |-> 0]
    /\ flight = [w \in Writers |-> {}]
    /\ made = [w \in Writers |-> {}]
    /\ waiting = [w \in Writers |-> {}]
    /\ pc = [w \in Writers |-> "new"]
    /\ seen = [w \in Writers |-> NoHead]
    /\ mine = [w \in Writers |-> NoHead]
    /\ db = [w \in Writers |-> {}]
    /\ follows = [w \in Writers |-> 0]
    /\ pending = [w \in Writers |-> 0]
    /\ acked = {}
    /\ commits = 0
    /\ faults = 0

(***************************************************************************)
(* A conditional write of the head: w replaces the head `old` with `new`.  *)
(* It is carried out or refused, and w is told; or it is carried out or    *)
(* not, and w is not told which.                                           *)
(***************************************************************************)
WriteHead(w, old, new, done, refused, unknown) ==
    \/ /\ head = old
       /\ head' = new
       /\ pc' = [pc EXCEPT ![w] = done]
       /\ UNCHANGED faults
    \/ /\ head # old
       /\ pc' = [pc EXCEPT ![w] = refused]
       /\ UNCHANGED <<head, faults, follows>>
    \/ /\ faults < MaxFaults
       /\ faults' = faults + 1
       /\ pc' = [pc EXCEPT ![w] = unknown]
       /\ \/ head = old /\ head' = new     \* the reply is lost
          \/ UNCHANGED head                \* the request is

\* What became of a write whose outcome was not told.
Resolve(w, old, new, done, again, refused) ==
    /\ pc' = [pc EXCEPT ![w] = IF head = new THEN done
                                ELSE IF head = old THEN again
                                ELSE refused]
    /\ UNCHANGED <<head, faults, follows>>

(***************************************************************************)
(* Starting                                                                *)
(***************************************************************************)
\* Nothing is restored for the first writer, so nothing is sealed either.
AfterClaim == IF Seal /\ ~NoSeal THEN "list" ELSE "restore"

ReadHead(w) ==
    /\ pc[w] \in {"new", "claim-read"}
    /\ seen' = [seen EXCEPT ![w] = head]
    /\ mine' = [mine EXCEPT ![w] = [gen |-> head.gen + 1, writer |-> w, data |-> head.data]]
    /\ pc' = [pc EXCEPT ![w] = "claim"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, db, pending, acked, commits, faults, follows>>

\* Refused, the claim starts over on top of the head that is there now.
Claim(w) ==
    /\ pc[w] = "claim"
    /\ WriteHead(w, seen[w], mine[w], AfterClaim, "claim-read", "claim-resolve")
    /\ UNCHANGED <<dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, follows>>

ClaimResolve(w) ==
    /\ pc[w] = "claim-resolve"
    /\ Resolve(w, seen[w], mine[w], AfterClaim, "claim", "claim-read")
    /\ UNCHANGED <<dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, follows>>

\* The files of a directory hold what was committed into it one by one.
Numbers(g) == {f[1] : f \in files[g]}
\* The files that hold a commit, and the last of them before one is missing:
\* what comes after cannot be read, and may have been acknowledged by no one.
Real(g) == {f[1] : f \in {x \in files[g] : x[2] # 0}}
Last(g) == CHOOSE n \in 0..(MaxCommits + 1) : (1..n) \subseteq Real(g) /\ (n + 1) \notin Real(g)
Commits(g) == dirs[g] \cup {f[2] : f \in {x \in files[g] : x[2] # 0 /\ x[1] <= Last(g)}}

(***************************************************************************)
(* Sealing the directory that is restored: list its files, then create     *)
(* the next one.  If the writer of the directory created it meanwhile,     *)
(* list again.  A seal that is there already, of a process that stopped    *)
(* before it published, does as well.                                      *)
(***************************************************************************)
List(w) ==
    /\ pc[w] = "list"
    /\ LET g == mine[w].data IN
       /\ listed' = [listed EXCEPT ![w] = Last(g)]
       /\ pc' = [pc EXCEPT ![w] = IF <<Last(g) + 1, 0>> \in files[g] THEN "restore" ELSE "seal"]
    /\ UNCHANGED <<head, dirs, files, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, faults, follows>>

PutSeal(w) ==
    /\ pc[w] = "seal"
    /\ LET g == mine[w].data
           n == listed[w] + 1 IN
       IF n \notin Numbers(g)
       THEN /\ files' = [files EXCEPT ![g] = @ \cup {<<n, 0>>}]
            /\ pc' = [pc EXCEPT ![w] = "restore"]
       ELSE /\ pc' = [pc EXCEPT ![w] = IF SealBlind THEN "restore" ELSE "list"]
            /\ UNCHANGED files
    /\ UNCHANGED <<head, dirs, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, faults, follows>>

\* A standby looks at the head and takes up the directory it points to.
\* What it had of another directory is of no use: the files of a directory
\* do not continue those of another.
Look(w) ==
    /\ Standby # "none"
    /\ pc[w] = "new"
    /\ head.data # 0
    /\ follows[w] # head.data
    /\ follows' = [follows EXCEPT ![w] = head.data]
    /\ db' = [db EXCEPT ![w] = {}]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, pc, seen, mine, pending, acked, commits, faults>>

\* It applies what is in that directory by now.
Follow(w) ==
    /\ Standby # "none"
    /\ pc[w] = "new"
    /\ follows[w] # 0
    /\ db' = [db EXCEPT ![w] = @ \cup Commits(follows[w])]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, pc, seen, mine, follows, pending, acked, commits, faults>>

\* The numbered files alone, without what the directory began with.
Increments(g) == {f[2] : f \in {x \in files[g] : x[2] # 0 /\ x[1] <= Last(g)}}

Restored(w) ==
    LET g == mine[w].data IN
    IF follows[w] = 0 \/ Standby = "none" THEN Commits(g)
    ELSE IF Standby = "any" THEN db[w] \cup Increments(g)
    ELSE IF follows[w] # g THEN Commits(g)
    ELSE IF Standby = "stale" THEN db[w]
    ELSE db[w] \cup Commits(g)

Restore(w) ==
    /\ pc[w] = "restore"
    /\ db' = [db EXCEPT ![w] = Restored(w)]
    /\ pc' = [pc EXCEPT ![w] = "replicate"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, seen, mine, pending, acked, commits, faults, follows>>

\* The directory of a generation is written by the process that claimed it,
\* and by no other.
Replicate(w) ==
    /\ pc[w] = "replicate"
    /\ dirs' = [dirs EXCEPT ![mine[w].gen] = db[w]]
    /\ seen' = [seen EXCEPT ![w] = mine[w]]
    /\ mine' = [mine EXCEPT ![w] = [mine[w] EXCEPT !.data = mine[w].gen]]
    /\ pc' = [pc EXCEPT ![w] = "publish"]
    /\ UNCHANGED <<head, files, listed, wrote, flight, made, waiting, db, pending, acked, commits, faults, follows>>

Publish(w) ==
    /\ pc[w] = "publish"
    /\ WriteHead(w, seen[w], mine[w], "serving", "fenced", "publish-resolve")
    /\ UNCHANGED <<dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, follows>>

PublishResolve(w) ==
    /\ pc[w] = "publish-resolve"
    /\ Resolve(w, seen[w], mine[w], "serving", "publish", "fenced")
    /\ UNCHANGED <<dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, follows>>

(***************************************************************************)
(* Committing                                                              *)
(***************************************************************************)
Begin(w) ==
    /\ Depth = 0
    /\ pc[w] = "serving"
    /\ commits < MaxCommits
    /\ commits' = commits + 1
    /\ pending' = [pending EXCEPT ![w] = commits + 1]
    /\ pc' = [pc EXCEPT ![w] = IF CheckFirst THEN "check" ELSE "upload"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, acked, faults, follows>>

\* Not into a numbered file: nothing keeps a writer that was replaced from
\* this, so it looks at the head afterwards.
Upload(w) ==
    /\ pc[w] = "upload"
    /\ db' = [db EXCEPT ![w] = @ \cup {pending[w]}]
    /\ dirs' = [dirs EXCEPT ![mine[w].gen] = @ \cup {pending[w]}]
    /\ pc' = [pc EXCEPT ![w] = IF CheckFirst THEN "ack" ELSE "check"]
    /\ UNCHANGED <<head, files, listed, wrote, flight, made, waiting, seen, mine, pending, acked, commits, faults, follows>>

\* Into the next numbered file, which is created only if it does not exist.
\* Only a seal can be in its place: no one else writes there.
UploadFile(w) ==
    /\ Seal
    /\ pc[w] = "upload"
    /\ LET g == mine[w].gen IN
       IF wrote[w] + 1 \notin Numbers(g)
       THEN /\ files' = [files EXCEPT ![g] = @ \cup {<<wrote[w] + 1, pending[w]>>}]
            /\ wrote' = [wrote EXCEPT ![w] = @ + 1]
            /\ db' = [db EXCEPT ![w] = @ \cup {pending[w]}]
            /\ pc' = [pc EXCEPT ![w] = "ack"]
       ELSE /\ pc' = [pc EXCEPT ![w] = "fenced"]
            /\ UNCHANGED <<files, wrote, db, follows>>
    /\ UNCHANGED <<head, dirs, listed, flight, made, waiting, seen, mine, pending, acked, commits, faults, follows>>

\* A writer that finds the head replaced stops for good.
Check(w) ==
    /\ pc[w] = "check"
    /\ pc' = [pc EXCEPT ![w] = IF head # mine[w] THEN "fenced"
                                ELSE IF CheckFirst THEN "upload" ELSE "ack"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, faults, follows>>

Ack(w) ==
    /\ pc[w] = "ack"
    /\ acked' = acked \cup {pending[w]}
    /\ pc' = [pc EXCEPT ![w] = "serving"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, commits, faults, follows>>

(***************************************************************************)
(* Committing without waiting for the commit before                        *)
(***************************************************************************)
Start(w) ==
    /\ Depth > 0
    /\ pc[w] = "serving"
    /\ commits < MaxCommits
    /\ Cardinality(flight[w]) < Depth
    /\ commits' = commits + 1
    /\ wrote' = [wrote EXCEPT ![w] = @ + 1]
    /\ flight' = [flight EXCEPT ![w] = @ \cup {<<wrote[w] + 1, commits + 1>>}]
    /\ db' = [db EXCEPT ![w] = @ \cup {commits + 1}]
    /\ UNCHANGED <<head, dirs, files, listed, made, waiting, pc, seen, mine, pending, acked, faults, follows>>

Create(w) ==
    /\ pc[w] = "serving"
    /\ \E f \in flight[w] :
        IF f[1] \notin Numbers(mine[w].gen)
        THEN /\ files' = [files EXCEPT ![mine[w].gen] = @ \cup {f}]
             /\ flight' = [flight EXCEPT ![w] = @ \ {f}]
             /\ made' = [made EXCEPT ![w] = @ \cup {f[1]}]
             /\ waiting' = [waiting EXCEPT ![w] = @ \cup {f}]
             /\ UNCHANGED pc
        ELSE /\ pc' = [pc EXCEPT ![w] = "fenced"]
             /\ UNCHANGED <<files, flight, made, waiting, follows>>
    /\ UNCHANGED <<head, dirs, listed, wrote, seen, mine, db, pending, acked, commits, faults, follows>>

Acknowledge(w) ==
    /\ pc[w] = "serving"
    /\ \E f \in waiting[w] :
        /\ AckEarly \/ (1..f[1]) \subseteq made[w]
        /\ acked' = acked \cup {f[2]}
        /\ waiting' = [waiting EXCEPT ![w] = @ \ {f}]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, pc, seen, mine, db, pending, commits, faults, follows>>

\* The writer removes what earlier generations left, in the background.
Remove(w) ==
    /\ pc[w] = "serving"
    /\ \E g \in Gens :
        /\ g < mine[w].gen
        /\ dirs' = [dirs EXCEPT ![g] = {}]
        /\ files' = [files EXCEPT ![g] = IF DropSeals THEN {} ELSE {f \in @ : f[2] = 0}]
    /\ UNCHANGED <<head, listed, wrote, flight, made, waiting, pc, seen, mine, db, pending, acked, commits, faults, follows>>

Stop(w) ==
    /\ pc[w] \notin {"new", "fenced", "stopped"}
    /\ pc' = [pc EXCEPT ![w] = "stopped"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, flight, made, waiting, seen, mine, db, pending, acked, commits, faults, follows>>

Next ==
    \E w \in Writers :
        \/ ReadHead(w) \/ Claim(w) \/ ClaimResolve(w)
        \/ List(w) \/ PutSeal(w)
        \/ Look(w) \/ Follow(w)
        \/ Restore(w) \/ Replicate(w)
        \/ Publish(w) \/ PublishResolve(w)
        \/ Begin(w) \/ Upload(w) \/ UploadFile(w) \/ Check(w) \/ Ack(w)
        \/ Start(w) \/ Create(w) \/ Acknowledge(w)
        \/ Remove(w)
        \/ Stop(w)

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)
TypeOK ==
    /\ head \in Heads
    /\ dirs \in [Gens -> SUBSET (1..MaxCommits)]
    /\ \A g \in Gens : files[g] \subseteq (1..(MaxCommits + 1)) \X (0..MaxCommits)
    /\ acked \subseteq 1..MaxCommits
    /\ commits \in 0..MaxCommits
    /\ faults \in 0..MaxFaults

\* What was acknowledged is in the directory that the head points to: the
\* next writer finds it.
AckedDurable == acked \subseteq Commits(head.data)

\* Two processes never both take themselves for the writer of one head.
OneWriter ==
    \A v, w \in Writers :
        (v # w /\ pc[v] \in {"serving", "upload", "check", "ack"}
               /\ pc[w] \in {"serving", "upload", "check", "ack"})
            => mine[v] # mine[w]

\* A process that goes on after a write of the head did write the head it
\* takes for its own: no generation has two owners.
OwnGeneration ==
    \A v, w \in Writers :
        (v # w /\ pc[v] \in {"list", "seal", "restore", "replicate", "publish", "publish-resolve", "serving", "upload", "check", "ack"}
               /\ pc[w] \in {"list", "seal", "restore", "replicate", "publish", "publish-resolve", "serving", "upload", "check", "ack"})
            => mine[v].gen # mine[w].gen

\* The generation of the head never goes back.
GenerationGrows == [][head'.gen >= head.gen]_vars
=============================================================================
