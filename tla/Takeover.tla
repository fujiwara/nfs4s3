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
(* A writer removes the directories of earlier generations.  It leaves     *)
(* their seals: a writer of long ago that wakes up would find its next     *)
(* file free.  DropSeals removes them as well, which is wrong.             *)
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
          None

VARIABLES head,      \* the head object: generation, writer and where the data is
          dirs,      \* per generation, the commits in its directory
          files,     \* per generation, its numbered files, as pairs of the number
                     \* and a commit, or 0 for a seal
          listed,    \* per process, the last file it found in the directory it restores
          wrote,     \* per process, how many files it has written into its own
          pc,        \* per process, its step
          seen,      \* per process, the head it read and replaces
          mine,      \* per process, the head it wrote, or means to write
          db,        \* per process, its database: the commits it has
          pending,   \* per process, the commit it has not acknowledged yet
          acked,     \* the commits that were acknowledged
          commits,   \* the number of commits that were begun
          faults

vars == <<head, dirs, files, listed, wrote, pc, seen, mine, db, pending, acked, commits, faults>>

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
    /\ pc = [w \in Writers |-> "new"]
    /\ seen = [w \in Writers |-> NoHead]
    /\ mine = [w \in Writers |-> NoHead]
    /\ db = [w \in Writers |-> {}]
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
       /\ UNCHANGED <<head, faults>>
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
    /\ UNCHANGED <<head, faults>>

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
    /\ UNCHANGED <<head, dirs, files, listed, wrote, db, pending, acked, commits, faults>>

\* Refused, the claim starts over on top of the head that is there now.
Claim(w) ==
    /\ pc[w] = "claim"
    /\ WriteHead(w, seen[w], mine[w], AfterClaim, "claim-read", "claim-resolve")
    /\ UNCHANGED <<dirs, files, listed, wrote, seen, mine, db, pending, acked, commits>>

ClaimResolve(w) ==
    /\ pc[w] = "claim-resolve"
    /\ Resolve(w, seen[w], mine[w], AfterClaim, "claim", "claim-read")
    /\ UNCHANGED <<dirs, files, listed, wrote, seen, mine, db, pending, acked, commits>>

\* The files of a directory hold what was committed into it one by one.
Commits(g) == dirs[g] \cup ({f[2] : f \in files[g]} \ {0})
Numbers(g) == {f[1] : f \in files[g]}
Last(g) == IF files[g] = {} THEN 0 ELSE CHOOSE n \in Numbers(g) : \A m \in Numbers(g) : m <= n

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
       /\ pc' = [pc EXCEPT ![w] = IF <<Last(g), 0>> \in files[g] THEN "restore" ELSE "seal"]
    /\ UNCHANGED <<head, dirs, files, wrote, seen, mine, db, pending, acked, commits, faults>>

PutSeal(w) ==
    /\ pc[w] = "seal"
    /\ LET g == mine[w].data
           n == listed[w] + 1 IN
       IF n \notin Numbers(g)
       THEN /\ files' = [files EXCEPT ![g] = @ \cup {<<n, 0>>}]
            /\ pc' = [pc EXCEPT ![w] = "restore"]
       ELSE /\ pc' = [pc EXCEPT ![w] = IF SealBlind THEN "restore" ELSE "list"]
            /\ UNCHANGED files
    /\ UNCHANGED <<head, dirs, listed, wrote, seen, mine, db, pending, acked, commits, faults>>

Restore(w) ==
    /\ pc[w] = "restore"
    /\ db' = [db EXCEPT ![w] = Commits(mine[w].data)]
    /\ pc' = [pc EXCEPT ![w] = "replicate"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, seen, mine, pending, acked, commits, faults>>

\* The directory of a generation is written by the process that claimed it,
\* and by no other.
Replicate(w) ==
    /\ pc[w] = "replicate"
    /\ dirs' = [dirs EXCEPT ![mine[w].gen] = db[w]]
    /\ seen' = [seen EXCEPT ![w] = mine[w]]
    /\ mine' = [mine EXCEPT ![w] = [mine[w] EXCEPT !.data = mine[w].gen]]
    /\ pc' = [pc EXCEPT ![w] = "publish"]
    /\ UNCHANGED <<head, files, listed, wrote, db, pending, acked, commits, faults>>

Publish(w) ==
    /\ pc[w] = "publish"
    /\ WriteHead(w, seen[w], mine[w], "serving", "fenced", "publish-resolve")
    /\ UNCHANGED <<dirs, files, listed, wrote, seen, mine, db, pending, acked, commits>>

PublishResolve(w) ==
    /\ pc[w] = "publish-resolve"
    /\ Resolve(w, seen[w], mine[w], "serving", "publish", "fenced")
    /\ UNCHANGED <<dirs, files, listed, wrote, seen, mine, db, pending, acked, commits>>

(***************************************************************************)
(* Committing                                                              *)
(***************************************************************************)
Begin(w) ==
    /\ pc[w] = "serving"
    /\ commits < MaxCommits
    /\ commits' = commits + 1
    /\ pending' = [pending EXCEPT ![w] = commits + 1]
    /\ pc' = [pc EXCEPT ![w] = IF CheckFirst THEN "check" ELSE "upload"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, seen, mine, db, acked, faults>>

\* Not into a numbered file: nothing keeps a writer that was replaced from
\* this, so it looks at the head afterwards.
Upload(w) ==
    /\ pc[w] = "upload"
    /\ db' = [db EXCEPT ![w] = @ \cup {pending[w]}]
    /\ dirs' = [dirs EXCEPT ![mine[w].gen] = @ \cup {pending[w]}]
    /\ pc' = [pc EXCEPT ![w] = IF CheckFirst THEN "ack" ELSE "check"]
    /\ UNCHANGED <<head, files, listed, wrote, seen, mine, pending, acked, commits, faults>>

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
            /\ UNCHANGED <<files, wrote, db>>
    /\ UNCHANGED <<head, dirs, listed, seen, mine, pending, acked, commits, faults>>

\* A writer that finds the head replaced stops for good.
Check(w) ==
    /\ pc[w] = "check"
    /\ pc' = [pc EXCEPT ![w] = IF head # mine[w] THEN "fenced"
                                ELSE IF CheckFirst THEN "upload" ELSE "ack"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, seen, mine, db, pending, acked, commits, faults>>

Ack(w) ==
    /\ pc[w] = "ack"
    /\ acked' = acked \cup {pending[w]}
    /\ pc' = [pc EXCEPT ![w] = "serving"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, seen, mine, db, pending, commits, faults>>

\* The writer removes what earlier generations left, in the background.
Remove(w) ==
    /\ pc[w] = "serving"
    /\ \E g \in Gens :
        /\ g < mine[w].gen
        /\ dirs' = [dirs EXCEPT ![g] = {}]
        /\ files' = [files EXCEPT ![g] = IF DropSeals THEN {} ELSE {f \in @ : f[2] = 0}]
    /\ UNCHANGED <<head, listed, wrote, pc, seen, mine, db, pending, acked, commits, faults>>

Stop(w) ==
    /\ pc[w] \notin {"new", "fenced", "stopped"}
    /\ pc' = [pc EXCEPT ![w] = "stopped"]
    /\ UNCHANGED <<head, dirs, files, listed, wrote, seen, mine, db, pending, acked, commits, faults>>

Next ==
    \E w \in Writers :
        \/ ReadHead(w) \/ Claim(w) \/ ClaimResolve(w)
        \/ List(w) \/ PutSeal(w)
        \/ Restore(w) \/ Replicate(w)
        \/ Publish(w) \/ PublishResolve(w)
        \/ Begin(w) \/ Upload(w) \/ UploadFile(w) \/ Check(w) \/ Ack(w)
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
