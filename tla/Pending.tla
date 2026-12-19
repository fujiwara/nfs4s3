------------------------------ MODULE Pending ------------------------------
(***************************************************************************)
(* What the metadata store says about the commit in progress.              *)
(*                                                                         *)
(* The store reports since when a commit has been waiting for the object   *)
(* store ("PendingSince").  The health check of the server calls it stuck  *)
(* when that is too long ago, so the value must not say "nothing waits"    *)
(* while something does, and must not make a wait look shorter than it is. *)
(*                                                                         *)
(* Two loops handle the groups of commits, and both touch the value:       *)
(*                                                                         *)
(*   - the commit loop takes a group, notes it, applies and uploads it,    *)
(*     and hands it to the settle loop.  With a pipeline it then goes on   *)
(*     to the next group.  If the upload fails for good it answers the     *)
(*     group itself;                                                       *)
(*   - the settle loop takes the groups in order, waits until each has     *)
(*     arrived, and answers its callers.                                   *)
(*                                                                         *)
(* A group is its number, which stands for the time it began: a smaller    *)
(* number began earlier.  The model compares three ways to keep the value: *)
(*                                                                         *)
(*   "after":  one variable.  The commit loop sets it if it is zero, the   *)
(*             settle loop sets it for the group it takes, and whoever     *)
(*             answers a group sets it to zero if no group is queued,      *)
(*             after the callers were answered: the store as it was;       *)
(*   "before": the same, set to zero before the callers are answered;      *)
(*   "list":   the groups that were noted and are not over, in order; the  *)
(*             value is the first of them: the store as it is.             *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS Groups,    \* how many groups of commits there are
          Variant,   \* "after", "before" or "list"
          Failures   \* an upload may fail for good

VARIABLES cl,        \* the commit loop: the group it handles and its step
          queue,     \* the groups handed to the settle loop
          sl,        \* the settle loop: the group it handles and its step
          value,     \* the variable of "after" and "before"
          list,      \* the list of "list"
          noted,     \* the groups that were noted as in progress
          over,      \* the groups whose wait for the object store is over
          answered   \* the groups whose callers were answered

vars == <<cl, queue, sl, value, list, noted, over, answered>>

Init ==
    /\ cl = [g |-> 1, pc |-> "note"]
    /\ queue = <<>>
    /\ sl = [g |-> 0, pc |-> "idle"]
    /\ value = 0
    /\ list = <<>>
    /\ noted = {}
    /\ over = {}
    /\ answered = {}

Without(s, g) == SelectSeq(s, LAMBDA x : x # g)

\* What the store reports: zero for nothing.
Reported == IF Variant = "list"
            THEN IF list = <<>> THEN 0 ELSE Head(list)
            ELSE value

\* What the one who answers a group does to the value.
Cleared == IF Len(queue) = 0 THEN 0 ELSE value

Next_(g) == IF g < Groups THEN [g |-> g + 1, pc |-> "note"] ELSE [g |-> g, pc |-> "done"]

\* The commit loop notes the group it took.
Note ==
    /\ cl.pc = "note"
    /\ noted' = noted \union {cl.g}
    /\ IF Variant = "list"
       THEN list' = Append(list, cl.g) /\ UNCHANGED value
       ELSE value' = (IF value = 0 THEN cl.g ELSE value) /\ UNCHANGED list
    /\ cl' = [cl EXCEPT !.pc = "upload"]
    /\ UNCHANGED <<queue, sl, over, answered>>

\* It has uploaded the group and hands it on.
Upload ==
    /\ cl.pc = "upload"
    /\ queue' = Append(queue, cl.g)
    /\ cl' = Next_(cl.g)
    /\ UNCHANGED <<sl, value, list, noted, over, answered>>

\* The upload failed for good: the commit loop answers the group itself.
Fail ==
    /\ Failures
    /\ cl.pc = "upload"
    /\ over' = over \union {cl.g}
    /\ answered' = answered \union {cl.g}
    /\ IF Variant = "list"
       THEN list' = Without(list, cl.g) /\ UNCHANGED value
       ELSE value' = Cleared /\ UNCHANGED list
    /\ cl' = Next_(cl.g)
    /\ UNCHANGED <<queue, sl, noted>>

\* The settle loop takes the next group.
Take ==
    /\ sl.pc = "idle"
    /\ queue # <<>>
    /\ sl' = [g |-> Head(queue), pc |-> "settle"]
    /\ queue' = Tail(queue)
    /\ IF Variant = "list"
       THEN UNCHANGED value
       ELSE value' = Head(queue)
    /\ UNCHANGED <<cl, list, noted, over, answered>>

\* The group has arrived.
Settle ==
    /\ sl.pc = "settle"
    /\ over' = over \union {sl.g}
    /\ sl' = [sl EXCEPT !.pc = IF Variant = "after" THEN "answer" ELSE "clear"]
    /\ UNCHANGED <<cl, queue, value, list, noted, answered>>

Clear ==
    /\ sl.pc = "clear"
    /\ IF Variant = "list"
       THEN list' = Without(list, sl.g) /\ UNCHANGED value
       ELSE value' = Cleared /\ UNCHANGED list
    /\ sl' = IF Variant = "after" THEN [g |-> 0, pc |-> "idle"] ELSE [sl EXCEPT !.pc = "answer"]
    /\ UNCHANGED <<cl, queue, noted, over, answered>>

Answer ==
    /\ sl.pc = "answer"
    /\ answered' = answered \union {sl.g}
    /\ sl' = IF Variant = "after" THEN [sl EXCEPT !.pc = "clear"] ELSE [g |-> 0, pc |-> "idle"]
    /\ UNCHANGED <<cl, queue, value, list, noted, over>>

Next == Note \/ Upload \/ Fail \/ Take \/ Settle \/ Clear \/ Answer

Spec == Init /\ [][Next]_vars

----------------------------------------------------------------------------

TypeOK ==
    /\ cl.g \in 1..Groups /\ cl.pc \in {"note", "upload", "done"}
    /\ sl.g \in 0..Groups /\ sl.pc \in {"idle", "settle", "clear", "answer"}
    /\ value \in 0..Groups
    /\ noted \subseteq 1..Groups /\ over \subseteq noted /\ answered \subseteq over

\* The groups that wait for the object store.
Waiting == noted \ over

\* While a group waits, the store says that something does.
Shown == Waiting # {} => Reported # 0

\* The store does not make the wait look shorter than it is: what it reports
\* began no later than any group that waits.
NotLate == \A g \in Waiting : Reported # 0 => Reported <= g

\* A caller that was answered does not find its own commit in progress.
AnsweredIsGone == \A g \in answered : Reported # g

\* When all is done, nothing is reported.
Quiet == (cl.pc = "done" /\ sl.pc = "idle" /\ queue = <<>>) => Reported = 0
=============================================================================
