------------------------------ MODULE Snapshot ------------------------------
(***************************************************************************)
(* Snapshots of the file system against the garbage collection, a crash,   *)
(* and the pruning of a copy of the bucket.                                *)
(*                                                                         *)
(* File data is in segments, objects that are written once (Gc.tla).  A    *)
(* snapshot is the metadata of one moment, written to an object (the       *)
(* dump), and a manifest that names the segments the dump refers to.  It   *)
(* copies no segment: while the snapshot is there, the garbage collection  *)
(* must leave them.  The server makes a snapshot in these steps:           *)
(*                                                                         *)
(*   1. it commits a record of the snapshot, as pending;                   *)
(*   2. it takes a view of the metadata of one moment and writes the dump; *)
(*   3. it commits, as holds, the segments the view refers to;             *)
(*   4. it writes the manifest;                                            *)
(*   5. it commits the record as complete.                                 *)
(*                                                                         *)
(* A run of the garbage collection reads the extents, and after them the   *)
(* records of the snapshots and their holds (ReadLate).  It deletes        *)
(* nothing while a snapshot is pending (HonourPending), and no segment     *)
(* that is held (HonourHolds).  A server that starts and finds a pending   *)
(* record removes the manifest and then the record: the snapshot was       *)
(* never made.  A snapshot is deleted manifest first, record after.        *)
(*                                                                         *)
(* The time of the model counts the views (clock).  WithCopy = FALSE       *)
(* leaves the copy out, to keep the model small.                           *)
(*                                                                         *)
(* A change of a file is applied first and in S3 later (Sync); a restart   *)
(* takes back what was not there.  The commits of a snapshot wait for S3,  *)
(* and what was applied before them is there with them.  So the manifest   *)
(* is written after the commit of the holds (HoldFirst): everything that   *)
(* the view saw is then in S3, and a crash cannot bring back a reference   *)
(* that the view did not see.                                              *)
(*                                                                         *)
(* Elsewhere a copy of the bucket receives the segments and the manifests  *)
(* some time after they were written, in any order, and no deletion.       *)
(* There a snapshot is complete when its manifest and all its segments     *)
(* have arrived.  Pruning keeps the snapshots from the newest complete one *)
(* on (m) and deletes the segments that none of them names, of those       *)
(* that were settled before the view of m was taken (Margin): committed,   *)
(* or given up.  A segment that was uploaded before and committed after    *)
(* is named by a later snapshot only.  In nfs4s3 the margin is an age: a   *)
(* segment older than the view of m by the margin of the pruning is taken  *)
(* for settled.                                                            *)
(*                                                                         *)
(* Not in the model: the order of the reads of the garbage collection      *)
(* against flushes and clones (Gc.tla); a file system that is put back to  *)
(* a snapshot, which refers again to segments that later snapshots do not  *)
(* name; the dump, which is written before the manifest and names what     *)
(* the manifest names.                                                     *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Files,
          Segments,
          Snaps,          \* numbers: a snapshot with a larger one is made later
          MaxRuns,        \* of the garbage collection
          MaxRestarts,
          MaxPrunes,
          HonourPending,  \* a run deletes nothing while a snapshot is pending
          HonourHolds,    \* a run deletes no segment that is held
          ReadLate,       \* a run reads the snapshots after the extents
          HoldFirst,      \* the manifest is written after the commit of the holds
          Margin,         \* pruning deletes only what was settled before the view
          WithCopy,       \* the copy of the bucket is there
          None

VARIABLES ref,        \* per file, the segment its data is in: metadata, as applied
          records,    \* the segments that have a record: metadata, as applied
          rec,        \* per snapshot, "none", "pending" or "complete": metadata, in S3 when committed
          holds,      \* per snapshot, the segments it holds: metadata, in S3 when committed
          durable,    \* ref and records as S3 has them
          objects,    \* the segments whose object exists
          uploaded,   \* the segments that were ever uploaded
          settled,    \* per segment, the time when it was committed or given up, or None
          manifest,   \* per snapshot, the segments its manifest names, or None: an object
          written,    \* per snapshot, the segments of the manifest that was ever written, or None
          taken,      \* per snapshot, the time when its view was taken, or None
          make,       \* the snapshot that is being made: in memory
          gc,         \* the run in progress: in memory
          clock,      \* how many views were taken: the time of the model
          dsegs,      \* the segments that have arrived at the copy
          dmanifests, \* the snapshots whose manifest has arrived at the copy
          arrived,    \* the segments that ever arrived
          pruned,     \* the segments that pruning deleted at the copy
          floor,      \* the time of the view of the snapshot that the last pruning kept from
          runs, restarts, prunes

vars == <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, gc,
          clock, dsegs, dmanifests, arrived, pruned, floor, runs, restarts, prunes>>

source == <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
copy == <<dsegs, dmanifests, arrived, pruned, floor, prunes>>

Idle == [pc |-> "idle", live |-> {}, pending |-> FALSE, held |-> {}, dead |-> {}]
NoMake == [pc |-> "idle", snap |-> None, view |-> {}]

Init ==
    /\ ref = [f \in Files |-> None]
    /\ records = {}
    /\ rec = [n \in Snaps |-> "none"]
    /\ holds = [n \in Snaps |-> {}]
    /\ durable = [ref |-> [f \in Files |-> None], records |-> {}]
    /\ objects = {}
    /\ uploaded = {}
    /\ settled = [s \in Segments |-> None]
    /\ manifest = [n \in Snaps |-> None]
    /\ written = [n \in Snaps |-> None]
    /\ taken = [n \in Snaps |-> None]
    /\ make = NoMake
    /\ gc = Idle
    /\ clock = 0
    /\ dsegs = {}
    /\ dmanifests = {}
    /\ arrived = {}
    /\ pruned = {}
    /\ floor = 0
    /\ runs = 0
    /\ restarts = 0
    /\ prunes = 0

Refs(r) == {r[f] : f \in Files} \ {None}

(***************************************************************************)
(* The files                                                               *)
(***************************************************************************)
\* The data of a write is uploaded before anything refers to it.
Upload(s) ==
    /\ s \notin uploaded
    /\ uploaded' = uploaded \cup {s}
    /\ objects' = objects \cup {s}
    /\ UNCHANGED <<ref, records, rec, holds, durable, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* The commit of a write: the record of the segment and the extent.
Write(f, s) ==
    /\ s \in objects
    /\ s \notin records
    /\ settled[s] = None
    /\ ref' = [ref EXCEPT ![f] = s]
    /\ records' = records \cup {s}
    /\ settled' = [settled EXCEPT ![s] = clock]
    /\ UNCHANGED <<rec, holds, durable, objects, uploaded, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* A clone: the file f refers to what the file g holds.
Clone(f, g) ==
    /\ f # g
    /\ ref[g] # None
    /\ ref[f] # ref[g]
    /\ ref' = [ref EXCEPT ![f] = ref[g]]
    /\ UNCHANGED <<records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* A file is removed.
Drop(f) ==
    /\ ref[f] # None
    /\ ref' = [ref EXCEPT ![f] = None]
    /\ UNCHANGED <<records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* What is applied reaches S3.
Sync ==
    /\ durable # [ref |-> ref, records |-> records]
    /\ durable' = [ref |-> ref, records |-> records]
    /\ UNCHANGED <<ref, records, rec, holds, objects, uploaded, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* A commit that waits for S3 takes with it what was applied before.
Persist == durable' = [ref |-> ref, records |-> records]

(***************************************************************************)
(* A snapshot                                                              *)
(***************************************************************************)
Begin(n) ==
    /\ make.pc = "idle"
    /\ rec[n] = "none"
    /\ written[n] = None
    /\ \A k \in Snaps : rec[k] = "none" \/ k < n
    /\ rec' = [rec EXCEPT ![n] = "pending"]
    /\ Persist
    /\ make' = [pc |-> "view", snap |-> n, view |-> {}]
    /\ UNCHANGED <<ref, records, holds, objects, uploaded, settled, manifest, written, taken, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

View ==
    /\ make.pc = "view"
    /\ make' = [make EXCEPT !.pc = IF HoldFirst THEN "hold" ELSE "manifest", !.view = Refs(ref)]
    /\ taken' = [taken EXCEPT ![make.snap] = clock + 1]
    /\ clock' = clock + 1
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, gc, runs, restarts>>
    /\ UNCHANGED copy

Hold ==
    /\ make.pc = "hold"
    /\ holds' = [holds EXCEPT ![make.snap] = make.view]
    /\ Persist
    /\ make' = [make EXCEPT !.pc = IF HoldFirst THEN "manifest" ELSE "complete"]
    /\ UNCHANGED <<ref, records, rec, objects, uploaded, settled, manifest, written, taken, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

Manifest ==
    /\ make.pc = "manifest"
    /\ manifest' = [manifest EXCEPT ![make.snap] = make.view]
    /\ written' = [written EXCEPT ![make.snap] = make.view]
    /\ make' = [make EXCEPT !.pc = IF HoldFirst THEN "complete" ELSE "hold"]
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, taken, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

Complete ==
    /\ make.pc = "complete"
    /\ rec' = [rec EXCEPT ![make.snap] = "complete"]
    /\ Persist
    /\ make' = NoMake
    /\ UNCHANGED <<ref, records, holds, objects, uploaded, settled, manifest, written, taken, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

\* A snapshot that is complete is deleted, and one that a server that went
\* away left pending is given up: the manifest first.
RemoveManifest(n) ==
    /\ make.snap # n
    /\ rec[n] # "none"
    /\ manifest[n] # None
    /\ manifest' = [manifest EXCEPT ![n] = None]
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

RemoveRecord(n) ==
    /\ make.snap # n
    /\ rec[n] # "none"
    /\ manifest[n] = None
    /\ rec' = [rec EXCEPT ![n] = "none"]
    /\ holds' = [holds EXCEPT ![n] = {}]
    /\ Persist
    /\ UNCHANGED <<ref, records, objects, uploaded, settled, manifest, written, taken, make, gc, clock, runs, restarts>>
    /\ UNCHANGED copy

(***************************************************************************)
(* The garbage collection                                                  *)
(***************************************************************************)
Pending == \E n \in Snaps : rec[n] = "pending"
Held == UNION {holds[n] : n \in Snaps}

GcStart ==
    /\ gc.pc = "idle"
    /\ runs < MaxRuns
    /\ runs' = runs + 1
    /\ gc' = [Idle EXCEPT !.pc = "extents", !.pending = Pending, !.held = Held]
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, clock, restarts>>
    /\ UNCHANGED copy

GcExtents ==
    /\ gc.pc = "extents"
    /\ gc' = [gc EXCEPT !.pc = "snapshots", !.live = Refs(ref), !.dead = records]
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, clock, runs, restarts>>
    /\ UNCHANGED copy

GcSnapshots ==
    /\ gc.pc = "snapshots"
    /\ LET pending == IF ReadLate THEN Pending ELSE gc.pending
           held == IF ReadLate THEN Held ELSE gc.held
           dead == (gc.dead \ gc.live) \ (IF HonourHolds THEN held ELSE {})
       IN gc' = [gc EXCEPT !.pc = "delete", !.dead = IF HonourPending /\ pending THEN {} ELSE dead]
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, clock, runs, restarts>>
    /\ UNCHANGED copy

\* What the run read is in S3 before an object goes (Gc.tla).
GcDelete(s) ==
    /\ gc.pc = "delete"
    /\ s \in gc.dead
    /\ durable = [ref |-> ref, records |-> records]
    /\ objects' = objects \ {s}
    /\ records' = records \ {s}
    /\ durable' = [durable EXCEPT !.records = @ \ {s}]
    /\ gc' = [gc EXCEPT !.dead = @ \ {s}]
    /\ UNCHANGED <<ref, rec, holds, uploaded, settled, manifest, written, taken, make, clock, runs, restarts>>
    /\ UNCHANGED copy

GcEnd ==
    /\ gc.pc = "delete"
    /\ gc' = Idle
    /\ UNCHANGED <<ref, records, rec, holds, durable, objects, uploaded, settled, manifest, written, taken, make, clock, runs, restarts>>
    /\ UNCHANGED copy

\* The server goes away at any step.  What is in memory is gone; the
\* metadata is what S3 has, and the uploads without a commit are given up.
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ ref' = durable.ref
    /\ records' = durable.records
    /\ make' = NoMake
    /\ gc' = Idle
    /\ settled' = [s \in Segments |-> IF s \in uploaded /\ settled[s] = None THEN clock ELSE settled[s]]
    /\ UNCHANGED <<rec, holds, durable, objects, uploaded, manifest, written, taken, clock, runs>>
    /\ UNCHANGED copy

(***************************************************************************)
(* The copy of the bucket                                                  *)
(***************************************************************************)
\* An object arrives once, whatever became of it where it was written.
ArriveSegment(s) ==
    /\ WithCopy
    /\ s \in uploaded \ arrived
    /\ arrived' = arrived \cup {s}
    /\ dsegs' = dsegs \cup {s}
    /\ UNCHANGED <<dmanifests, pruned, floor, prunes>>
    /\ UNCHANGED source

ArriveManifest(n) ==
    /\ WithCopy
    /\ written[n] # None
    /\ n \notin dmanifests
    /\ taken[n] >= floor
    /\ dmanifests' = dmanifests \cup {n}
    /\ UNCHANGED <<dsegs, arrived, pruned, floor, prunes>>
    /\ UNCHANGED source

CompleteAtCopy(n) == n \in dmanifests /\ written[n] \subseteq dsegs

\* Pruning keeps the snapshots from the complete one m on.
Prune(m) ==
    /\ prunes < MaxPrunes
    /\ CompleteAtCopy(m)
    /\ \A n \in dmanifests : CompleteAtCopy(n) => n <= m
    /\ LET kept == {n \in dmanifests : n >= m}
           named == UNION {written[n] : n \in kept}
           old(s) == IF Margin THEN settled[s] # None /\ settled[s] < taken[m] ELSE TRUE
           gone == {s \in dsegs \ named : old(s)}
       IN /\ dsegs' = dsegs \ gone
          /\ pruned' = pruned \cup gone
          /\ dmanifests' = kept
    /\ floor' = taken[m]
    /\ prunes' = prunes + 1
    /\ UNCHANGED arrived
    /\ UNCHANGED source

Next ==
    \/ Sync
    \/ \E s \in Segments : Upload(s) \/ GcDelete(s) \/ ArriveSegment(s)
    \/ \E f \in Files, s \in Segments : Write(f, s)
    \/ \E f \in Files, g \in Files : Clone(f, g)
    \/ \E f \in Files : Drop(f)
    \/ \E n \in Snaps : Begin(n) \/ RemoveManifest(n) \/ RemoveRecord(n) \/ ArriveManifest(n) \/ Prune(n)
    \/ View \/ Hold \/ Manifest \/ Complete
    \/ GcStart \/ GcExtents \/ GcSnapshots \/ GcEnd
    \/ Restart

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)
\* The data of every file is there, now and after a restart.
NoDangling ==
    /\ Refs(ref) \subseteq objects
    /\ Refs(durable.ref) \subseteq objects

\* Whatever a manifest names is there, for as long as the manifest is: a
\* snapshot can be read, and can be copied, whenever it can be seen.
SnapshotWhole == \A n \in Snaps : manifest[n] # None => manifest[n] \subseteq objects

\* At the copy, pruning has taken nothing that a snapshot from the one it
\* kept from on names, whether its manifest has arrived yet or not.
CopyWhole == \A n \in Snaps : written[n] # None /\ taken[n] >= floor => written[n] \cap pruned = {}
=============================================================================
