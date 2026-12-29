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
(* Some of the flushes are moves (Moves): the repacking of a segment, the  *)
(* merging of small segments and the move of inline data to a segment.  A  *)
(* move reads what a file holds, without a lock that lasts, copies it into *)
(* a new segment as a flush does, and points the file there.  The file may *)
(* have been written or removed meanwhile, so the commit of a move, under  *)
(* the lock of the file, changes nothing unless the file still holds       *)
(* exactly what the move read (CheckMove).  What a file holds is the flush *)
(* that wrote it (src), which stands for the place in the segment: two     *)
(* flushes of a file can share a segment.                                  *)
(*                                                                         *)
(* Some of the flushes are copies (Copies): COPY of NFSv4.2.  A copy reads   *)
(* what another file holds, has S3 copy the object of that segment to a    *)
(* new segment (CopyObject), and commits the record of the new segment     *)
(* and the extent of its own file, as a flush does.  It needs no check at  *)
(* its commit: the file gets what the other file held when the copy read   *)
(* it.  The new object exists before anything points to it, like an        *)
(* upload, so the copy is a flight and the new segment remembers the       *)
(* number of the next one.  CopyFlight = FALSE is a copy that is not,      *)
(* which is wrong: the run takes the new object for a stray.  The object   *)
(* that is copied may be gone by then, deleted by a run after the other    *)
(* file was removed; the copy then fails and ends.                         *)
(*                                                                         *)
(* Some of the flushes are clones (Clones): CLONE of NFSv4.2.  A clone     *)
(* uploads nothing: under the locks of both files it reads what the other  *)
(* file holds and points its own file to the same place of the same        *)
(* segment.  So a reference to a segment that is long settled appears at   *)
(* a file that had none, and the other file can lose its own right after.  *)
(* The run reads the extents file by file (ScanByFile), not at once: it    *)
(* can pass the one file before the clone and the other after its removal  *)
(* and see no reference at all.  So a clone is a flight too, and notes     *)
(* the segment it is about to refer to before its commit (NoteClones):     *)
(* the segment is in flight until the clone ends, and the run, after it    *)
(* has read the extents, leaves alone the segments that were noted since   *)
(* it asked for those in flight (AskAgain).  Either alone is wrong.        *)
(*                                                                         *)
(* A file that is removed is gone with its number, and a flush of it that  *)
(* was under way finds no file at its commit (Removals).  It commits the   *)
(* record of its segment and no extent: the segment is known, and garbage  *)
(* unless another flush put data of a file there.  That commit is like any *)
(* other: applied first and in S3 later, and whoever made it need not hold *)
(* a lock until then.  CheckGone = FALSE is a flush that does not look     *)
(* whether its file is still there, which is wrong: it gives data to a     *)
(* file that was removed.                                                  *)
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
          Moves,         \* the flushes that move what a file holds and write nothing new
          CheckMove,     \* a move commits only when the file holds what it read
          Copies,        \* the flushes that copy what another file holds
          CopyFlight,    \* the segment of a copy is in flight until the copy ends
          Clones,        \* the flushes that point a file to what another file holds
          NoteClones,    \* a clone notes the segment before its commit
          AskAgain,      \* the run leaves alone what was noted while it read the extents
          ScanByFile,    \* the run reads the extents of one file at a time
          Removals,      \* files are removed while flushes of them are under way
          CheckGone,     \* a flush whose file was removed commits no extent
          None

VARIABLES extent,     \* per file, the segment its data is in: metadata, as applied
          src,        \* per file, the flush whose data it holds: metadata, as applied
          latest,     \* per file, the flush that wrote it last, or None when it was removed since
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

vars == <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

\* noted: the segments that clones noted since the run asked which are in
\* flight.  scanned and live: the files whose extents the run has read, and
\* the segments they pointed to.
Idle == [pc |-> "idle", unsettled |-> {}, judged |-> {}, dead |-> {}, listed |-> {}, stray |-> None, read |-> 0,
         noted |-> {}, scanned |-> {}, live |-> {}]
NewFlush == [pc |-> "new", file |-> None, seg |-> None, seq |-> 0, from |-> None, data |-> None, other |-> None, gone |-> FALSE]

Init ==
    /\ extent = [f \in Files |-> None]
    /\ src = [f \in Files |-> None]
    /\ latest = [f \in Files |-> None]
    /\ records = {}
    /\ durable = [extent |-> [f \in Files |-> None], src |-> [f \in Files |-> None], records |-> {}, changes |-> 0]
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
Active == {flush[x].seq : x \in {y \in Flushes : flush[y].pc \in {"begun", "packed", "noted", "committed"}}}

\* A segment that may still gain references.
InFlight(s) == UseFlights /\ born[s] # None /\ \E q \in Active : q < born[s]

\* A clone holds the locks of its two files from its note to its commit.
Locked(f) == \E x \in Clones : flush[x].pc = "noted" /\ f \in {flush[x].file, flush[x].other}

(***************************************************************************)
(* Flushes                                                                 *)
(***************************************************************************)
\* A write has its own data.  A move reads what the file holds.
Begin(x, f) ==
    /\ flush[x].pc = "new"
    /\ x \notin Copies \cup Clones
    /\ x \in Moves => extent[f] # None
    /\ flush' = [flush EXCEPT ![x] = [pc |-> "begun", file |-> f, seg |-> None, seq |-> next,
                                      from |-> IF x \in Moves THEN extent[f] ELSE None,
                                      data |-> IF x \in Moves THEN src[f] ELSE x, other |-> None, gone |-> FALSE]]
    /\ next' = next + 1
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, born, gc, runs, restarts, seenDead>>

\* A copy to the file f reads what the file g holds.
BeginCopy(x, f, g) ==
    /\ flush[x].pc = "new"
    /\ x \in Copies
    /\ f # g
    /\ extent[g] # None
    /\ flush' = [flush EXCEPT ![x] = [pc |-> "begun", file |-> f, seg |-> None, seq |-> next,
                                      from |-> extent[g], data |-> src[g], other |-> None, gone |-> FALSE]]
    /\ next' = next + 1
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, born, gc, runs, restarts, seenDead>>

\* S3 copies the object of the segment that was read to a new segment.
CopyObject(x, s) ==
    /\ x \in Copies
    /\ flush[x].pc = "begun"
    /\ s \notin created
    /\ flush[x].from \in objects
    /\ created' = created \cup {s}
    /\ uploaded' = uploaded \cup {s}
    /\ objects' = objects \cup {s}
    /\ born' = [born EXCEPT ![s] = IF CopyFlight THEN next ELSE None]
    /\ flush' = [flush EXCEPT ![x].pc = "packed", ![x].seg = s]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, next, gc, seenDead, runs, restarts>>

\* A clone of the file g to the file f begins: a flight, and nothing else.
BeginClone(x, f, g) ==
    /\ flush[x].pc = "new"
    /\ x \in Clones
    /\ f # g
    /\ flush' = [flush EXCEPT ![x] = [pc |-> "begun", file |-> f, seg |-> None, seq |-> next,
                                      from |-> None, data |-> None, other |-> g, gone |-> FALSE]]
    /\ next' = next + 1
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, born, gc, runs, restarts, seenDead>>

\* Under the locks of both files, the clone reads what the other file
\* holds and notes the segment.
NoteClone(x) ==
    /\ x \in Clones
    /\ flush[x].pc = "begun"
    /\ LET s == extent[flush[x].other]
       IN /\ s # None
          /\ flush' = [flush EXCEPT ![x].pc = "noted", ![x].seg = s, ![x].from = s, ![x].data = src[flush[x].other]]
          /\ born' = IF NoteClones THEN [born EXCEPT ![s] = next] ELSE born
          /\ gc' = IF NoteClones THEN [gc EXCEPT !.noted = @ \cup {s}] ELSE gc
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, next, seenDead, runs, restarts>>

\* The commit of a clone, still under the locks: the other file holds what
\* was read.
CommitClone(x) ==
    /\ x \in Clones
    /\ flush[x].pc = "noted"
    /\ extent[flush[x].other] = flush[x].from
    /\ src[flush[x].other] = flush[x].data
    /\ extent' = [extent EXCEPT ![flush[x].file] = flush[x].seg]
    /\ src' = [src EXCEPT ![flush[x].file] = flush[x].data]
    /\ latest' = [latest EXCEPT ![flush[x].file] = flush[x].data]
    /\ flush' = [flush EXCEPT ![x].pc = "committed"]
    /\ changes' = changes + 1
    /\ UNCHANGED <<records, durable, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* The packer puts the data of the flushes that wait into a new segment.
Pack(s, xs) ==
    /\ s \notin created
    /\ xs # {}
    /\ xs \cap (Copies \cup Clones) = {}
    /\ \A x \in xs : flush[x].pc = "begun"
    /\ created' = created \cup {s}
    /\ born' = [born EXCEPT ![s] = next]
    /\ flush' = [x \in Flushes |-> IF x \in xs THEN [flush[x] EXCEPT !.pc = "packed", !.seg = s] ELSE flush[x]]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, uploaded, next, gc, seenDead, runs, restarts>>

Upload(s) ==
    /\ s \in created \ uploaded
    /\ \E x \in Flushes : flush[x].pc = "packed" /\ flush[x].seg = s
    /\ uploaded' = uploaded \cup {s}
    /\ objects' = objects \cup {s}
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, created, flush, born, next, gc, seenDead, runs, restarts>>

\* The commit of a flush: the record of the segment and the extent.
Commit(x) ==
    /\ flush[x].pc = "packed"
    /\ flush[x].seg \in uploaded
    /\ ~Locked(flush[x].file)
    /\ ~(CheckGone /\ flush[x].gone)
    /\ LET f == flush[x].file
           \* The file holds what the move read.
           same == extent[f] = flush[x].from /\ src[f] = flush[x].data
       IN /\ records' = records \cup {flush[x].seg}
          /\ IF x \in Moves /\ CheckMove /\ ~same
               THEN UNCHANGED <<extent, src>>
               ELSE /\ extent' = [extent EXCEPT ![f] = flush[x].seg]
                    /\ src' = [src EXCEPT ![f] = flush[x].data]
          \* What a flush of a removed file writes was not written to
          \* the file that has the name now.
          /\ latest' = IF x \in Moves \/ flush[x].gone THEN latest ELSE [latest EXCEPT ![f] = flush[x].data]
    /\ flush' = [flush EXCEPT ![x].pc = "committed"]
    /\ changes' = changes + 1
    /\ UNCHANGED <<durable, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* The commit of a flush whose file was removed: the record of the segment
\* alone.
CommitGone(x) ==
    /\ CheckGone
    /\ flush[x].pc = "packed"
    /\ flush[x].gone
    /\ flush[x].seg \in uploaded
    /\ records' = records \cup {flush[x].seg}
    /\ flush' = [flush EXCEPT ![x].pc = "committed"]
    /\ changes' = changes + 1
    /\ UNCHANGED <<extent, src, latest, durable, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* The flight ends, after the commit or without one.
End(x) ==
    /\ flush[x].pc \in {"begun", "packed", "noted", "committed"}
    /\ flush' = [flush EXCEPT ![x].pc = "done"]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

\* A file is removed or truncated.
Drop(f) ==
    /\ extent[f] # None
    /\ ~Locked(f)
    /\ extent' = [extent EXCEPT ![f] = None]
    /\ src' = [src EXCEPT ![f] = None]
    /\ latest' = [latest EXCEPT ![f] = None]
    /\ changes' = changes + 1
    /\ UNCHANGED <<records, durable, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

\* A file is removed: the flushes of it that are under way find it gone.
\* What is written to the name afterwards is another file.
Remove(f) ==
    /\ Removals
    /\ ~Locked(f)
    /\ \E x \in Flushes : flush[x].file = f /\ flush[x].pc \in {"begun", "packed"} /\ ~flush[x].gone
    /\ extent' = [extent EXCEPT ![f] = None]
    /\ src' = [src EXCEPT ![f] = None]
    /\ latest' = [latest EXCEPT ![f] = None]
    /\ flush' = [x \in Flushes |-> IF flush[x].file = f /\ flush[x].pc \in {"begun", "packed"}
                                    THEN [flush[x] EXCEPT !.gone = TRUE] ELSE flush[x]]
    /\ changes' = changes + 1
    /\ UNCHANGED <<records, durable, objects, created, uploaded, born, next, gc, seenDead, runs, restarts>>

(***************************************************************************)
(* The garbage collection                                                  *)
(***************************************************************************)
GcStart ==
    /\ gc.pc = "idle"
    /\ runs < MaxRuns
    /\ runs' = runs + 1
    /\ gc' = [Idle EXCEPT !.pc = "records",
                          !.unsettled = IF SettleLate THEN {} ELSE {s \in Segments : InFlight(s)}]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, restarts>>

GcRecords ==
    /\ gc.pc = "records"
    /\ gc' = [gc EXCEPT !.pc = IF SettleLate THEN "settle" ELSE "extents", !.judged = records \ gc.unsettled,
                        !.noted = IF SettleLate THEN @ ELSE {}]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcSettle ==
    /\ gc.pc = "settle"
    /\ gc' = [gc EXCEPT !.pc = "extents", !.judged = {s \in gc.judged : ~InFlight(s)}, !.noted = {}]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

\* The extents of one file.
GcScan(f) ==
    /\ ScanByFile
    /\ gc.pc = "extents"
    /\ f \notin gc.scanned
    /\ gc' = [gc EXCEPT !.scanned = @ \cup {f}, !.live = @ \cup {extent[f]}]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcExtents ==
    /\ gc.pc = "extents"
    /\ ScanByFile => gc.scanned = Files
    /\ LET live == IF ScanByFile THEN gc.live ELSE {extent[f] : f \in Files}
           dead == (gc.judged \ live) \ (IF AskAgain THEN gc.noted ELSE {})
       IN /\ gc' = [gc EXCEPT !.pc = "delete", !.dead = IF Grace THEN dead \cap seenDead ELSE dead,
                             !.read = changes]
          /\ seenDead' = dead
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, runs, restarts>>

\* The object first, then the record.
GcDeleteObject(s) ==
    /\ gc.pc = "delete"
    /\ s \in gc.dead
    /\ WaitDurable => durable.changes >= gc.read
    /\ objects' = objects \ {s}
    /\ gc' = [gc EXCEPT !.pc = "delete-record", !.stray = s]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcDeleteRecord ==
    /\ gc.pc = "delete-record"
    /\ records' = records \ {gc.stray}
    /\ changes' = changes + 1
    /\ gc' = [gc EXCEPT !.pc = "delete", !.dead = @ \ {gc.stray}, !.stray = None]
    /\ UNCHANGED <<extent, src, latest, durable, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcList ==
    /\ gc.pc = "delete"
    /\ gc.dead = {}
    /\ gc' = [gc EXCEPT !.pc = "strays", !.listed = objects]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

\* Of each object: is it in flight, then has it a record, then delete it.
GcStrayFlight(s) ==
    /\ gc.pc = "strays"
    /\ s \in gc.listed
    /\ gc' = [gc EXCEPT !.listed = @ \ {s},
                        !.pc = IF InFlight(s) THEN "strays" ELSE "stray-record",
                        !.stray = IF InFlight(s) THEN None ELSE s]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcStrayRecord ==
    /\ gc.pc = "stray-record"
    /\ gc' = [gc EXCEPT !.pc = IF gc.stray \in records THEN "strays" ELSE "stray-delete",
                        !.stray = IF gc.stray \in records THEN None ELSE @]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcStrayDelete ==
    /\ gc.pc = "stray-delete"
    /\ objects' = objects \ {gc.stray}
    /\ gc' = [gc EXCEPT !.pc = "strays", !.stray = None]
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, created, uploaded, flush, born, next, seenDead, runs, restarts>>

GcEnd ==
    /\ gc.pc = "strays"
    /\ gc.listed = {}
    /\ gc' = Idle
    /\ UNCHANGED <<extent, src, latest, records, durable, changes, objects, created, uploaded, flush, born, next, seenDead, runs, restarts>>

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
    /\ src' = durable.src
    /\ latest' = durable.src
    /\ records' = durable.records
    /\ changes' = durable.changes
    /\ UNCHANGED <<durable, objects, created, uploaded, runs>>

\* What is applied reaches S3.
Sync ==
    /\ durable.changes # changes
    /\ durable' = [extent |-> extent, src |-> src, records |-> records, changes |-> changes]
    /\ UNCHANGED <<extent, src, latest, records, changes, objects, created, uploaded, flush, born, next, gc, seenDead, runs, restarts>>

Next ==
    \/ Sync
    \/ \E x \in Flushes, f \in Files : Begin(x, f)
    \/ \E x \in Flushes, f \in Files, g \in Files : BeginCopy(x, f, g)
    \/ \E x \in Flushes, s \in Segments : CopyObject(x, s)
    \/ \E s \in Segments, xs \in SUBSET Flushes : Pack(s, xs)
    \/ \E s \in Segments : Upload(s) \/ GcDeleteObject(s) \/ GcStrayFlight(s)
    \/ \E x \in Flushes : Commit(x) \/ CommitGone(x) \/ End(x)
    \/ \E x \in Flushes, f \in Files, g \in Files : BeginClone(x, f, g)
    \/ \E x \in Flushes : NoteClone(x) \/ CommitClone(x)
    \/ \E f \in Files : Drop(f) \/ Remove(f) \/ GcScan(f)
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

\* A file holds what was written to it last, and nothing when it was
\* removed: a move changes where the data is, not the data.
Current == \A f \in Files : src[f] = latest[f] /\ (extent[f] = None <=> src[f] = None)

\* A segment that an extent points to has its record: the garbage
\* collection finds every segment that is in use.
Recorded == \A f \in Files : extent[f] # None => extent[f] \in records
=============================================================================
