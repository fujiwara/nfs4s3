-------------------------------- MODULE Early --------------------------------
(***************************************************************************)
(* Callers that wait for S3 and callers that do not, on one file system.   *)
(*                                                                         *)
(* The changes are applied to the metadata in one order and reach S3 in    *)
(* that order (Lazy.tla): an upload carries everything applied before it.  *)
(* A caller that does not wait is answered when its change is applied; a   *)
(* timer uploads it later.  A caller that waits is answered when its       *)
(* change is in S3.  One that waits and has nothing to change itself, as   *)
(* the commit of a file whose writes a flush has already applied, asks the *)
(* store to upload what is applied, and is answered then.                  *)
(*                                                                         *)
(* A file system where nobody was ever answered early does not ask: it     *)
(* would cost a turn of the commit loop for nothing.  The file system      *)
(* keeps a mark that says whether a change was answered early, and asks    *)
(* only with the mark.                                                     *)
(*                                                                         *)
(* MarkFirst: the mark is set before the change is applied.  Set after     *)
(* it, a caller that waits comes between the two, finds no mark, and is    *)
(* told that everything before it is in S3.                                *)
(*                                                                         *)
(* A crash leaves what is in S3, and a process without the mark.           *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS MaxChanges,
          MarkFirst

VARIABLES applied,  \* how many changes are in the metadata
          durable,  \* how many of them are in S3
          mark,     \* a change was answered early, or is about to be
          step,     \* where the caller that does not wait is
          told,     \* how many changes a caller that waits was told are in S3
          changes   \* how many changes were made in all, to bound the model

vars == <<applied, durable, mark, step, told, changes>>

Init ==
    /\ applied = 0
    /\ durable = 0
    /\ mark = FALSE
    /\ step = "idle"
    /\ told = 0
    /\ changes = 0

Max(a, b) == IF a > b THEN a ELSE b

\* The caller that does not wait takes the first of its two steps.
EarlyBegin ==
    /\ step = "idle"
    /\ changes < MaxChanges
    /\ changes' = changes + 1
    /\ step' = "half"
    /\ IF MarkFirst
         THEN mark' = TRUE /\ UNCHANGED applied
         ELSE applied' = applied + 1 /\ UNCHANGED mark
    /\ UNCHANGED <<durable, told>>

\* It takes the second.  It is answered when its change is applied.
EarlyEnd ==
    /\ step = "half"
    /\ step' = "idle"
    /\ IF MarkFirst
         THEN applied' = applied + 1 /\ UNCHANGED mark
         ELSE mark' = TRUE /\ UNCHANGED applied
    /\ UNCHANGED <<durable, told, changes>>

\* A caller that waits changes something: the upload of its change carries
\* what was applied before.
WaitChange ==
    /\ changes < MaxChanges
    /\ changes' = changes + 1
    /\ applied' = applied + 1
    /\ durable' = applied + 1
    /\ told' = Max(told, applied + 1)
    /\ UNCHANGED <<mark, step>>

\* A caller that waits has nothing to change: with the mark it asks the
\* store to upload what is applied.
WaitNothing ==
    /\ told' = Max(told, applied)
    /\ durable' = IF mark THEN applied ELSE durable
    /\ UNCHANGED <<applied, mark, step, changes>>

\* The time that changes may wait for their upload is over.
Timer ==
    /\ durable < applied
    /\ durable' = applied
    /\ UNCHANGED <<applied, mark, step, told, changes>>

Crash ==
    /\ applied' = durable
    /\ mark' = FALSE
    /\ step' = "idle"
    /\ UNCHANGED <<durable, told, changes>>

Next ==
    \/ EarlyBegin
    \/ EarlyEnd
    \/ WaitChange
    \/ WaitNothing
    \/ Timer
    \/ Crash

Spec == Init /\ [][Next]_vars

TypeOK == durable <= applied

\* A caller that waits was told the truth: what it was answered for, and
\* every change before, is in S3, whoever made it.
WaitedDurable == told <= durable
=============================================================================
