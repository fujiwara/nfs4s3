-------------------------------- MODULE Save --------------------------------
(***************************************************************************)
(* A program saves a document: it writes a new file and renames it over    *)
(* the old one.  The server answers before S3 has the changes (--async     *)
(* all), and can go away at any step.                                      *)
(*                                                                         *)
(* A write stays in the buffer of the file.  A flush takes what the buffer *)
(* holds, uploads it, and applies the commit that makes the file refer to  *)
(* it.  A rename applies a commit.  Commits reach S3 in the order in which *)
(* they were applied (Lazy.tla), some time later; what the next server     *)
(* finds is a prefix of them.                                              *)
(*                                                                         *)
(* Waits is what the rename of a file over another waits for:              *)
(*   "applied"   the commit of a flush of what the file held when the      *)
(*               rename was asked for is applied;                          *)
(*   "uploaded"  that data is uploaded, and its commit may come later:     *)
(*               wrong;                                                    *)
(*   "nothing"   as nfs4s3 was.                                            *)
(*                                                                         *)
(* Another program may write the file once more while it is renamed.  The  *)
(* rename does not wait for that write: it was not finished when the       *)
(* rename was asked for.  What the buffer holds is the whole file, so a    *)
(* flush of a later write has the earlier ones.                            *)
(*                                                                         *)
(* Not in the model: a flush that fails (its data goes back to the buffer, *)
(* and the rename fails), and modes in which the rename itself waits for   *)
(* S3, where the order is the same.                                        *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS Waits

VARIABLES pc,       \* what the program does next
          buf,      \* the write that the buffer holds and no flush took; 0: none
          flight,   \* the write that a flush took; 0: no flush under way
          stored,   \* the writes whose data is in S3
          applied,  \* the commits in the local database: a write, or Rename
          durable   \* how many of them are in S3

vars == <<pc, buf, flight, stored, applied, durable>>

Rename == 0
Writes == {1, 2}

Init ==
    /\ pc = "write"
    /\ buf = 0
    /\ flight = 0
    /\ stored = {}
    /\ applied = <<>>
    /\ durable = 0

\* The program writes the new file, and closes it: that waits for nothing.
Write ==
    /\ pc = "write"
    /\ buf' = 1
    /\ pc' = "rename"
    /\ UNCHANGED <<flight, stored, applied, durable>>

\* Someone else writes the file again, after the rename was asked for.
Late ==
    /\ pc # "write"
    /\ buf # 2 /\ flight # 2
    /\ \A i \in 1..Len(applied) : applied[i] # 2
    /\ buf' = 2
    /\ UNCHANGED <<pc, flight, stored, applied, durable>>

\* A flush, by its timer or for the rename: one at a time for a file.
FlushBegin ==
    /\ flight = 0
    /\ buf # 0
    /\ flight' = buf
    /\ buf' = 0
    /\ UNCHANGED <<pc, stored, applied, durable>>

\* The data is in S3 before any metadata refers to it.
FlushUpload ==
    /\ flight # 0
    /\ flight \notin stored
    /\ stored' = stored \cup {flight}
    /\ UNCHANGED <<pc, buf, flight, applied, durable>>

FlushApply ==
    /\ flight \in stored
    /\ applied' = Append(applied, flight)
    /\ flight' = 0
    /\ UNCHANGED <<pc, buf, stored, durable>>

Flushed == \E i \in 1..Len(applied) : applied[i] \in Writes

Ready ==
    CASE Waits = "applied"  -> Flushed
      [] Waits = "uploaded" -> stored # {}
      [] Waits = "nothing"  -> TRUE

DoRename ==
    /\ pc = "rename"
    /\ Ready
    /\ applied' = Append(applied, Rename)
    /\ pc' = "done"
    /\ UNCHANGED <<buf, flight, stored, durable>>

\* The commits reach S3 in their order.
Upload ==
    /\ durable < Len(applied)
    /\ \E n \in (durable + 1)..Len(applied) : durable' = n
    /\ UNCHANGED <<pc, buf, flight, stored, applied>>

Next ==
    \/ Write
    \/ Late
    \/ FlushBegin
    \/ FlushUpload
    \/ FlushApply
    \/ DoRename
    \/ Upload

Spec == Init /\ [][Next]_vars

\* What the next server finds, if this one goes away now.
Found == {applied[i] : i \in 1..durable}

TypeOK == durable <= Len(applied)

\* No commit refers to data that is not in S3.
ReferredIsStored == \A i \in 1..Len(applied) : applied[i] \in Writes => applied[i] \in stored

\* The document is the old one, or it is the new file with what was written
\* to it: never the new file without its data.
OldOrNew == Rename \in Found => Found \cap Writes # {}
=============================================================================
