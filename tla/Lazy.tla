-------------------------------- MODULE Lazy --------------------------------
(***************************************************************************)
(* The commit loop of the metadata store: which requests it answers, and   *)
(* what is in S3 by then.                                                  *)
(*                                                                         *)
(* A request is a batch that waits for S3 (Commit), a batch that is        *)
(* answered when it is applied to the local database (CommitLazy), or no   *)
(* batch at all (Sync), which asks that everything applied before it be in *)
(* S3.  The loop takes the requests that wait, applies their batches in    *)
(* one transaction and answers the lazy ones.  The others join the next    *)
(* group.                                                                  *)
(*                                                                         *)
(* One upload is under way at a time, and the loop goes on taking requests *)
(* meanwhile.  An upload begins when none is under way and the next group  *)
(* has someone who waits, or the timer of the lazy batches fired, or the   *)
(* store ends.  It takes with it what was applied when it began: what is   *)
(* applied after that may or may not be in it.  When it has arrived, the   *)
(* group that began it is answered.  A group with nothing to upload, by    *)
(* the count of the loop, is answered without an upload.                   *)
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
(* Joins: a request that is taken while an upload is under way is answered *)
(* with that upload.  That is wrong, and what the loop must not do now     *)
(* that it takes requests during an upload: the upload began before the    *)
(* batch was applied.                                                      *)
(*                                                                         *)
(* Not in the model: the pipeline, with which an upload counts as begun    *)
(* for the next one before it has arrived (Takeover.tla has it), and       *)
(* fencing, after which no group is applied.                               *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS MaxBatches,
          Sticky,
          Joins

VARIABLES applied,    \* how many batches are in the local database
          durable,    \* how many of them are in S3
          unsynced,   \* the count of the loop: batches applied since the last upload began
          waits,      \* someone in the next group waits for S3
          due,        \* the timer of the lazy batches fired
          uploading,  \* an upload is under way
          cover,      \* how many batches were applied when it began
          answer,     \* how many batches the group it answers is behind; 0: nobody waits
          promised,   \* how many batches the requests that were told "in S3" were behind
          closing,    \* the store is asked to end
          failed,     \* an upload was given up
          done        \* the loop has ended

vars == <<applied, durable, unsynced, waits, due, uploading, cover, answer,
          promised, closing, failed, done>>

Kinds == {"commit", "lazy", "sync"}

Init ==
    /\ applied = 0
    /\ durable = 0
    /\ unsynced = 0
    /\ waits = FALSE
    /\ due = FALSE
    /\ uploading = FALSE
    /\ cover = 0
    /\ answer = 0
    /\ promised = 0
    /\ closing = FALSE
    /\ failed = FALSE
    /\ done = FALSE

Max(a, b) == IF a > b THEN a ELSE b

Refuses == Sticky /\ failed

\* The loop takes some requests, also while an upload is under way.
Take(kinds) ==
    /\ ~done
    /\ kinds # {}
    /\ UNCHANGED <<durable, due, uploading, cover, promised, closing, failed, done>>
    /\ IF Refuses
         THEN UNCHANGED <<applied, unsynced, waits, answer>>
         ELSE LET batches == Cardinality(kinds \cap {"commit", "lazy"})
                  now == applied + batches
                  w == kinds \cap {"commit", "sync"} # {}
              IN /\ now <= MaxBatches
                 /\ applied' = now
                 /\ IF Joins /\ uploading /\ w
                      THEN /\ answer' = now
                           /\ UNCHANGED <<unsynced, waits>>
                      ELSE /\ unsynced' = unsynced + batches
                           /\ waits' = (waits \/ w)
                           /\ UNCHANGED answer

\* The time that lazy batches may wait is over.
Timer ==
    /\ ~done
    /\ unsynced > 0
    /\ ~due
    /\ due' = TRUE
    /\ UNCHANGED <<applied, durable, unsynced, waits, uploading, cover, answer,
                   promised, closing, failed, done>>

\* No upload is under way and the next group has a reason for one.
Begin ==
    /\ ~done
    /\ ~uploading
    /\ ~Refuses
    /\ waits \/ due \/ (closing /\ unsynced > 0)
    /\ waits' = FALSE
    /\ due' = FALSE
    /\ UNCHANGED <<applied, durable, closing, failed, done>>
    /\ IF unsynced = 0
         THEN \* Nothing to upload, by the count.
              /\ promised' = IF waits THEN Max(promised, applied) ELSE promised
              /\ UNCHANGED <<unsynced, uploading, cover, answer>>
         ELSE /\ uploading' = TRUE
              /\ cover' = applied
              /\ answer' = IF waits THEN applied ELSE 0
              /\ unsynced' = 0
              /\ UNCHANGED promised

\* The upload has arrived, or its tries ended with the store.
End ==
    /\ uploading
    /\ uploading' = FALSE
    /\ UNCHANGED <<applied, unsynced, waits, due, cover, answer, closing, done>>
    /\ \/ /\ durable' = cover
          /\ promised' = Max(promised, answer)
          /\ UNCHANGED failed
       \/ /\ closing
          /\ failed' = TRUE
          /\ UNCHANGED <<durable, promised>>

Close ==
    /\ ~closing
    /\ closing' = TRUE
    /\ UNCHANGED <<applied, durable, unsynced, waits, due, uploading, cover, answer,
                   promised, failed, done>>

\* The loop ends when nothing is left for it to upload.
Done ==
    /\ closing
    /\ ~done
    /\ ~uploading
    /\ Refuses \/ (unsynced = 0 /\ ~waits)
    /\ done' = TRUE
    /\ UNCHANGED <<applied, durable, unsynced, waits, due, uploading, cover, answer,
                   promised, closing, failed>>

Next ==
    \/ \E kinds \in SUBSET Kinds : Take(kinds)
    \/ Timer
    \/ Begin
    \/ End
    \/ Close
    \/ Done

Spec == Init /\ [][Next]_vars

TypeOK == durable <= applied /\ applied <= MaxBatches

\* Who was told that its batch, or everything before its Sync, is in S3
\* was told the truth.
SyncDurable == promised <= durable

\* A store that ended without giving up an upload left nothing behind.
ClosedDurable == done /\ ~failed => durable = applied
=============================================================================
