--------------------------------- MODULE Gc ---------------------------------
(***************************************************************************)
(* The garbage collection of segments against flushes.                     *)
(*                                                                         *)
(* File data is in segments, objects that are written once.  A flush       *)
(* uploads a segment and commits then, in one commit of the metadata, the  *)
(* record of the segment and the extent of a file that points into it.  A  *)
(* segment can hold the data of several flushes, which commit one by one.  *)
(*                                                                         *)
(* A run of the garbage collection (vfs.FS.GC):                            *)
(*                                                                         *)
(*   - reads the records of the segments, then the extents, and deletes    *)
(*     the segments that no extent points to: the object first, then the   *)
(*     record;                                                             *)
(*   - lists the objects and deletes those without a record (strays: what  *)
(*     an upload leaves when its commit never happens).                    *)
(*                                                                         *)
(* Both would take a segment whose flushes have not all committed yet for  *)
(* garbage.  So every flush is a flight, numbered in the order they begin, *)
(* and a segment remembers the number of the next flight when it was       *)
(* created: until all flights with a lower number have ended, the run      *)
(* leaves the segment alone (vfs.flights).  A restart forgets the flights, *)
(* and ends the flushes with them.                                         *)
(*                                                                         *)
(* Which segments are in flight must be asked after the records were read  *)
(* (SettleLate).  Asked before, as nfs4s3 did until this model was         *)
(* written, a segment that is created and recorded in between is judged    *)
(* by the extents although one of its flushes has yet to commit.           *)
(*                                                                         *)
(* A segment without references is only deleted by a run when an earlier   *)
(* run saw it so, which stands for the grace time (Grace).  That is there  *)
(* for the readers that found the segment referenced, and nothing here     *)
(* depends on it: the properties hold without.  It happened to cover the   *)
(* mistake above.                                                          *)
(*                                                                         *)
(* UseFlights = FALSE is a garbage collection without flights, which is    *)
(* wrong.                                                                  *)
(*                                                                         *)
(* A change of the metadata is applied to the local database first and is  *)
(* in S3 some time later (Sync); whoever made it waits for that.  A        *)
(* restart restores what S3 has.  The run does not wait with those who     *)
(* change: it reads what is applied.  So before it deletes an object it    *)
(* must wait until what it read is in S3 (WaitDurable), or a restart       *)
(* brings back an extent that points to the object it deleted.  nfs4s3     *)
(* waited only with --async, where the wait was known to be needed.        *)
(*                                                                         *)
(* Not in the model: time, and so the readers, and the age below which a   *)
(* stray is kept, which guards against the uploads of a server that was    *)
(* taken over and still runs.                                              *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Files,
          Segments,
          Flushes,
          MaxRuns,       \* of the garbage collection
          MaxRestarts,
          UseFlights,
          SettleLate,    \* ask which segments are in flight after reading the records
          Grace,         \* delete only what an earlier run saw without references
          WaitDurable,   \* delete an object only when what the run read is in S3
          None

VARIABLES extent,     \* per file, the segment its data is in: metadata, as applied
          records,    \* the segments that have a record: metadata, as applied
          durable,    \* the metadata that is in S3: extent, records and the number of its changes
          changes,    \* how many changes of the metadata were applied
          objects,    \* the segments whose object exists
          created,    \* the segments that were ever created
          uploaded,   \* the segments that were ever uploaded
          flush,      \* per flush, its step, file, segment and flight number
          born,       \* per segment, the number of the next flight at its creation: in memory
          next,       \* the number of the next flight: in memory
          gc,         \* the run in progress: in memory
          seenDead,   \* the segments the last run saw without references: in memory
          runs,
          restarts

vars == <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

Idle == [pc |-> "idle", unsettled |-> {}, judged |-> {}, dead |-> {}, listed |-> {}, stray |-> None, read |-> 0]
NewFlush == [pc |-> "new", file |-> None, seg |-> None, seq |-> 0]

Init ==
    /\ extent = [f \in Files |-> None]
    /\ records = {}
    /\ durable = [extent |-> [f \in Files |-> None], records |-> {}, changes |-> 0]
    /\ changes = 0
    /\ objects = {}
    /\ created = {}
    /\ uploaded = {}
    /\ flush = [x \in Flushes |-> NewFlush]
    /\ born = [s \in Segments |-> None]
    /\ next = 0
    /\ gc = Idle
    /\ seenDead = {}
    /\ runs = 0
    /\ restarts = 0

\* The flights that have not ended.
Active == {flush[x].seq : x \in {y \in Flushes : flush[y].pc \in {"begun", "packed", "committed"}}}

\* A segment that may still gain references.
InFlight(s) == UseFlights /\ born[s] # None /\ \E q \in Active : q < born[s]

(***************************************************************************)
(* Flushes                                                                 *)
(***************************************************************************)
Begin(x, f) ==
    /\ flush[x].pc = "new"
    /\ flush' = [flush EXCEPT ![x] = [pc |-> "begun", file |-> f, seg |-> None, seq |-> next]]
    /\ next' = next + 1
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, born, gc, runs, restarts, seenDead>>

\* The packer puts the data of the flushes that wait into a new segment.
Pack(s, xs) ==
    /\ s \notin created
    /\ xs # {}
    /\ \A x \in xs : flush[x].pc = "begun"
    /\ created' = created \cup {s}
    /\ born' = [born EXCEPT ![s] = next]
    /\ flush' = [x \in Flushes |-> IF x \in xs THEN [flush[x] EXCEPT !.pc = "packed", !.seg = s] ELSE flush[x]]
    /\ UNCHANGED <<extent, records, durable, changes, objects, uploaded, next, gc, seenDead, runs, restarts>>

Upload(s) ==
    /\ s \in created \ uploaded
    /\ \E x \in Flushes : flush[x].pc = "packed" /\ flush[x].seg = s
    /\ uploaded' = uploaded \cup {s}
    /\ objects' = objects \cup {s}
    /\ UNCHANGED <<extent, records, durable, changes, created, flush, born, next, gc, seenDead, runs, restarts>>

\* The commit of a flush: the record of the segment and the extent.
Commit(x) ==
    /\ flush[x].pc = "packed"
    /\ flush[x].seg \in uploaded
    /\ records' = records \cup {flush[x].seg}
    /\ extent' = [extent EXCEPT ![flush[x].file] = flush[x].seg]
    /\ flush' = [flush EXCEPT ![x].pc = "committed"]
    /\ changes' = changes + 1
    /\ UNCHANGED <<durable, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* The flight ends, after the commit or without one.
End(x) ==
    /\ flush[x].pc \in {"begun", "packed", "committed"}
    /\ flush' = [flush EXCEPT ![x].pc = "done"]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* A file is removed or truncated.
Drop(f) ==
    /\ extent[f] # None
    /\ extent' = [extent EXCEPT ![f] = None]
    /\ changes' = changes + 1
    /\ UNCHANGED <<records, durable, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

(***************************************************************************)
(* The garbage collection                                                  *)
(***************************************************************************)
GcStart ==
    /\ gc.pc = "idle"
    /\ runs < MaxRuns
    /\ runs' = runs + 1
    /\ gc' = [Idle EXCEPT !.pc = "records",
                          !.unsettled = IF SettleLate THEN {} ELSE {s \in Segments : InFlight(s)}]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, restarts>>

GcRecords ==
    /\ gc.pc = "records"
    /\ gc' = [gc EXCEPT !.pc = IF SettleLate THEN "settle" ELSE "extents", !.judged = records \ gc.unsettled]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcSettle ==
    /\ gc.pc = "settle"
    /\ gc' = [gc EXCEPT !.pc = "extents", !.judged = {s \in gc.judged : ~InFlight(s)}]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcExtents ==
    /\ gc.pc = "extents"
    /\ LET dead == gc.judged \ {extent[f] : f \in Files}
       IN /\ gc' = [gc EXCEPT !.pc = "delete", !.dead = IF Grace THEN dead \cap seenDead ELSE dead,
                             !.read = changes]
          /\ seenDead' = dead
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, runs, restarts>>

\* The object first, then the record.
GcDeleteObject(s) ==
    /\ gc.pc = "delete"
    /\ s \in gc.dead
    /\ WaitDurable => durable.changes >= gc.read
    /\ objects' = objects \ {s}
    /\ gc' = [gc EXCEPT !.pc = "delete-record", !.stray = s]
    /\ UNCHANGED <<extent, records, durable, changes, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcDeleteRecord ==
    /\ gc.pc = "delete-record"
    /\ records' = records \ {gc.stray}
    /\ changes' = changes + 1
    /\ gc' = [gc EXCEPT !.pc = "delete", !.dead = @ \ {gc.stray}, !.stray = None]
    /\ UNCHANGED <<extent, durable, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcList ==
    /\ gc.pc = "delete"
    /\ gc.dead = {}
    /\ gc' = [gc EXCEPT !.pc = "strays", !.listed = objects]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

\* Of each object: is it in flight, then has it a record, then delete it.
GcStrayFlight(s) ==
    /\ gc.pc = "strays"
    /\ s \in gc.listed
    /\ gc' = [gc EXCEPT !.listed = @ \ {s},
                        !.pc = IF InFlight(s) THEN "strays" ELSE "stray-record",
                        !.stray = IF InFlight(s) THEN None ELSE s]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcStrayRecord ==
    /\ gc.pc = "stray-record"
    /\ gc' = [gc EXCEPT !.pc = IF gc.stray \in records THEN "strays" ELSE "stray-delete",
                        !.stray = IF gc.stray \in records THEN None ELSE @]
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcStrayDelete ==
    /\ gc.pc = "stray-delete"
    /\ objects' = objects \ {gc.stray}
    /\ gc' = [gc EXCEPT !.pc = "strays", !.stray = None]
    /\ UNCHANGED <<extent, records, durable, changes, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcEnd ==
    /\ gc.pc = "strays"
    /\ gc.listed = {}
    /\ gc' = Idle
    /\ UNCHANGED <<extent, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

\* The server goes away at any step.  What is in memory is gone, and the
\* flushes with it.
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ flush' = [x \in Flushes |-> IF flush[x].pc = "new" THEN flush[x] ELSE [flush[x] EXCEPT !.pc = "done"]]
    /\ born' = [s \in Segments |-> None]
    /\ next' = 0
    /\ gc' = Idle
    /\ seenDead' = {}
    /\ extent' = durable.extent
    /\ records' = durable.records
    /\ changes' = durable.changes
    /\ UNCHANGED <<durable, objects, created, uploaded, runs>>

\* What is applied reaches S3.
Sync ==
    /\ durable.changes # changes
    /\ durable' = [extent |-> extent, records |-> records, changes |-> changes]
    /\ UNCHANGED <<extent, records, changes, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

Next ==
    \/ Sync
    \/ \E x \in Flushes, f \in Files : Begin(x, f)
    \/ \E s \in Segments, xs \in SUBSET Flushes : Pack(s, xs)
    \/ \E s \in Segments : Upload(s) \/ GcDeleteObject(s) \/ GcStrayFlight(s)
    \/ \E x \in Flushes : Commit(x) \/ End(x)
    \/ \E f \in Files : Drop(f)
    \/ GcStart \/ GcRecords \/ GcSettle \/ GcExtents \/ GcDeleteRecord \/ GcList
    \/ GcStrayRecord \/ GcStrayDelete \/ GcEnd
    \/ Restart

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)
TypeOK ==
    /\ extent \in [Files -> Segments \cup {None}]
    /\ records \subseteq Segments
    /\ objects \subseteq uploaded
    /\ uploaded \subseteq created
    /\ created \subseteq Segments

\* The data of every file is there: as the server sees it now, and as the
\* next one sees it after a restart.
NoDangling ==
    /\ \A f \in Files : extent[f] # None => extent[f] \in objects
    /\ \A f \in Files : durable.extent[f] # None => durable.extent[f] \in objects

\* A segment that an extent points to has its record: the garbage
\* collection finds every segment that is in use.
Recorded == \A f \in Files : extent[f] # None => extent[f] \in records
=============================================================================
