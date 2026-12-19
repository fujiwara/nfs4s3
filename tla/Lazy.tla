-------------------------------- MODULE Lazy --------------------------------
(***************************************************************************)
(* The commit loop of the metadata store: which requests it answers, and   *)
(* what is in S3 by then.                                                  *)
(*                                                                         *)
(* A request is a batch that waits for S3 (Commit), a batch that is        *)
(* answered when it is applied to the local database (CommitLazy), or no   *)
(* batch at all (Sync), which asks that everything applied before it be in *)
(* S3.  The loop takes the requests that wait as a group, applies their    *)
(* batches in one transaction and answers the lazy ones.  If nobody in the *)
(* group waits, that is all: it counts the batches as not synced, and a    *)
(* timer makes it sync later.  Otherwise it uploads, which takes with it   *)
(* everything that was applied, and answers the group.  A group with       *)
(* nothing to upload, by that count, is answered without an upload.        *)
(*                                                                         *)
(* An upload is tried until it succeeds.  Only the end of the store ends   *)
(* the tries: then the group is answered with an error, and its batches,   *)
(* and those of lazy requests before it, are applied and not in S3.        *)
(*                                                                         *)
(* Sticky: after an upload was given up, every later request is refused.   *)
(* Without it, as nfs4s3 was, the count of what is not synced forgot the   *)
(* batches of the group that was given up, and a Sync behind it was        *)
(* answered as if there were nothing to upload.                            *)
(*                                                                         *)
(* Not in the model: the pipeline, which uploads groups while earlier ones *)
(* are on their way (Takeover.tla has it), and fencing, after which no     *)
(* group is applied.                                                       *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS MaxBatches,
          Sticky

VARIABLES applied,    \* how many batches are in the local database
          durable,    \* how many of them are in S3
          unsynced,   \* the count of the loop: batches that were applied and not uploaded
          promised,   \* how many batches the requests that were told "in S3" were behind
          closing,    \* the store is asked to end
          failed,     \* an upload was given up
          done        \* the loop has ended

vars == <<applied, durable, unsynced, promised, closing, failed, done>>

Kinds == {"commit", "lazy", "sync"}

Init ==
    /\ applied = 0
    /\ durable = 0
    /\ unsynced = 0
    /\ promised = 0
    /\ closing = FALSE
    /\ failed = FALSE
    /\ done = FALSE

Max(a, b) == IF a > b THEN a ELSE b

\* The loop takes a group: some requests, or none when the timer fired or
\* when it is the last one.  last: the store ends with this group.
Group(kinds, last) ==
    /\ ~done
    /\ last => closing
    /\ kinds = {} => (last \/ unsynced > 0)
    /\ done' = last
    /\ UNCHANGED closing
    /\ IF Sticky /\ failed
         THEN UNCHANGED <<applied, durable, unsynced, promised, failed>>
         ELSE LET batches == Cardinality(kinds \cap {"commit", "lazy"})
                  now == applied + batches
                  waits == kinds \cap {"commit", "sync"} # {}
                  sync == waits \/ kinds = {} \/ last
              IN /\ now <= MaxBatches
                 /\ applied' = now
                 /\ IF ~sync
                      THEN /\ unsynced' = unsynced + batches
                           /\ UNCHANGED <<durable, promised, failed>>
                      ELSE IF batches + unsynced = 0
                             THEN \* Nothing to upload, by the count.
                                  /\ promised' = IF waits THEN Max(promised, now) ELSE promised
                                  /\ UNCHANGED <<durable, unsynced, failed>>
                             ELSE \/ /\ durable' = now
                                     /\ unsynced' = 0
                                     /\ promised' = IF waits THEN Max(promised, now) ELSE promised
                                     /\ UNCHANGED failed
                                  \/ \* The tries end with the store.
                                     /\ closing
                                     /\ failed' = TRUE
                                     /\ UNCHANGED <<durable, unsynced, promised>>

Close ==
    /\ ~closing
    /\ closing' = TRUE
    /\ UNCHANGED <<applied, durable, unsynced, promised, failed, done>>

Next ==
    \/ \E kinds \in SUBSET Kinds, last \in BOOLEAN : Group(kinds, last)
    \/ Close

Spec == Init /\ [][Next]_vars

TypeOK == durable <= applied /\ applied <= MaxBatches

\* Who was told that its batch, or everything before its Sync, is in S3
\* was told the truth.
SyncDurable == promised <= durable

\* A store that ended without giving up an upload left nothing behind.
ClosedDurable == done /\ ~failed => durable = applied
=============================================================================
