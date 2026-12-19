------------------------------- MODULE Clients -------------------------------
(***************************************************************************)
(* The records of the clients against expiry, the grace period and         *)
(* restarts.                                                               *)
(*                                                                         *)
(* The opens and locks of the clients are in memory.  After a restart the  *)
(* server lets the clients that it has a record of take back what they     *)
(* held (reclaim) for a grace period, in which nobody gets anything new.   *)
(* Only the name of a client is recorded, not what it held: a reclaim is   *)
(* granted to whoever has a record.                                        *)
(*                                                                         *)
(* So the record of a client says: this client may hold something that     *)
(* nobody else was given since.  It must be gone, in S3, before the server *)
(* gives to another what the client held (RFC 8881, 8.4.3).  The state of  *)
(* a client is discarded when its lease runs out, and when it does not     *)
(* come back in the grace period.                                          *)
(*                                                                         *)
(* The model has one lock.  A client holds it, or held it and has yet to   *)
(* learn what became of it (stale): then it tries to reclaim when it       *)
(* reaches a server, and learns from the answer.  A client that is told    *)
(* no gives up; that is what an application sees as a lost lock.           *)
(*                                                                         *)
(* Gate: nothing new is granted while the record of a client whose state   *)
(* was discarded may still be there.  Without it, as nfs4s3 was, the       *)
(* record was deleted after the state table was unlocked, and another      *)
(* client could be given the lock, and answered, before the deletion had   *)
(* arrived.                                                                *)
(*                                                                         *)
(* RecordAt: when the record of a client is written.  "session", as        *)
(* nfs4s3 was: when the client makes its first session.  "complete": when  *)
(* it says that it has nothing more to reclaim, which a client does after  *)
(* its reclaims and before it asks for anything new; a client that has     *)
(* reclaimed something keeps the record it has.  With "session" a client   *)
(* that lost the lock is recorded anew before it has learned so, and a     *)
(* restart at that moment lets it reclaim.                                 *)
(*                                                                         *)
(* Not in the model: time.  A client whose lease ran out stops using what  *)
(* it holds by its own clock; here it is stale from the moment the server  *)
(* discards it.  And that the deletion of a record does happen in the end. *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Clients,
          MaxCrashes,
          MaxExpiries,
          Gate,        \* grant nothing new while a record is to be deleted
          RecordAt,    \* "session" or "complete"
          None

VARIABLES record,       \* the clients with a record: in S3
          confirmed,    \* the clients with a session: in memory, as all below but claim and passed
          complete,     \* those of them that have nothing more to reclaim
          reclaimed,    \* those of them that took something back
          holder,       \* who holds the lock, as the server knows
          grace,
          reclaimable,  \* the clients that may reclaim in this grace period
          forgetting,   \* the clients whose state was discarded and whose record may be there
          claim,        \* per client: "none", "holds" or "stale"
          passed,       \* per client: another was given the lock since it held it
          crashes,
          expiries

vars == <<record, confirmed, complete, reclaimed, holder, grace, reclaimable, forgetting, claim, passed, crashes, expiries>>

Init ==
    /\ record = {}
    /\ confirmed = {}
    /\ complete = {}
    /\ reclaimed = {}
    /\ holder = None
    /\ grace = FALSE
    /\ reclaimable = {}
    /\ forgetting = {}
    /\ claim = [c \in Clients |-> "none"]
    /\ passed = [c \in Clients |-> FALSE]
    /\ crashes = 0
    /\ expiries = 0

\* The record a client should have, as the server decides when it writes.
Wanted(c) ==
    \/ c \in reclaimable
    \/ IF RecordAt = "session" THEN c \in confirmed ELSE c \in complete \cup reclaimed

\* The end of the grace period: the clients that did not come back lose
\* their state.
EndOfGrace(recl) == forgetting \cup recl

\* A client makes a session.
Connect(c) ==
    /\ c \notin confirmed
    /\ confirmed' = confirmed \cup {c}
    /\ record' = IF RecordAt = "session" THEN record \cup {c} ELSE record
    /\ UNCHANGED <<complete, reclaimed, holder, grace, reclaimable, forgetting, claim, passed, crashes, expiries>>

\* A client tries to take back the lock, and learns from the answer.
Reclaim(c) ==
    /\ c \in confirmed \ complete
    /\ claim[c] = "stale"
    /\ IF grace /\ c \in reclaimable /\ holder = None
         THEN /\ holder' = c
              /\ reclaimed' = reclaimed \cup {c}
              /\ claim' = [claim EXCEPT ![c] = "holds"]
              /\ passed' = [d \in Clients |-> IF d # c /\ claim[d] = "stale" THEN TRUE ELSE passed[d]]
         ELSE /\ claim' = [claim EXCEPT ![c] = "none"]
              /\ passed' = [passed EXCEPT ![c] = FALSE]
              /\ UNCHANGED <<holder, reclaimed>>
    /\ UNCHANGED <<record, confirmed, complete, grace, reclaimable, forgetting, crashes, expiries>>

\* A client says that it has nothing more to reclaim.  When it was the
\* last one that could, the grace period ends.
Complete(c) ==
    /\ c \in confirmed \ complete
    /\ claim[c] # "stale"
    /\ complete' = complete \cup {c}
    /\ record' = IF RecordAt = "complete" THEN record \cup {c} ELSE record
    /\ reclaimable' = reclaimable \ {c}
    /\ grace' = (grace /\ reclaimable' # {})
    /\ UNCHANGED <<confirmed, reclaimed, holder, forgetting, claim, passed, crashes, expiries>>

\* The time of the grace period is up.
GraceEnd ==
    /\ grace
    /\ grace' = FALSE
    /\ reclaimable' = {}
    /\ forgetting' = EndOfGrace(reclaimable)
    /\ UNCHANGED <<record, confirmed, complete, reclaimed, holder, claim, passed, crashes, expiries>>

\* A client is given the lock.
Lock(c) ==
    /\ c \in complete
    /\ ~grace
    /\ Gate => forgetting = {}
    /\ claim[c] = "none"
    /\ holder = None
    /\ holder' = c
    /\ claim' = [claim EXCEPT ![c] = "holds"]
    /\ passed' = [d \in Clients |-> IF d # c /\ claim[d] = "stale" THEN TRUE ELSE passed[d]]
    /\ UNCHANGED <<record, confirmed, complete, reclaimed, grace, reclaimable, forgetting, crashes, expiries>>

Unlock(c) ==
    /\ holder = c
    /\ claim[c] = "holds"
    /\ holder' = None
    /\ claim' = [claim EXCEPT ![c] = "none"]
    /\ UNCHANGED <<record, confirmed, complete, reclaimed, grace, reclaimable, forgetting, passed, crashes, expiries>>

\* The lease of a client runs out: its state goes, in memory.
Expire(c) ==
    /\ c \in confirmed
    /\ expiries < MaxExpiries
    /\ expiries' = expiries + 1
    /\ confirmed' = confirmed \ {c}
    /\ complete' = complete \ {c}
    /\ reclaimed' = reclaimed \ {c}
    /\ holder' = IF holder = c THEN None ELSE holder
    /\ claim' = [claim EXCEPT ![c] = IF @ = "holds" THEN "stale" ELSE @]
    /\ forgetting' = forgetting \cup {c}
    /\ UNCHANGED <<record, grace, reclaimable, passed, crashes>>

\* The record of a client is made what it should be, and that is in S3.
Forget(c) ==
    /\ c \in forgetting
    /\ forgetting' = forgetting \ {c}
    /\ record' = IF Wanted(c) THEN record ELSE record \ {c}
    /\ UNCHANGED <<confirmed, complete, reclaimed, holder, grace, reclaimable, claim, passed, crashes, expiries>>

\* The server goes away and the next one starts with the records.
Crash ==
    /\ crashes < MaxCrashes
    /\ crashes' = crashes + 1
    /\ confirmed' = {}
    /\ complete' = {}
    /\ reclaimed' = {}
    /\ holder' = None
    /\ forgetting' = {}
    /\ grace' = (record # {})
    /\ reclaimable' = record
    /\ claim' = [c \in Clients |-> IF claim[c] = "holds" THEN "stale" ELSE claim[c]]
    /\ UNCHANGED <<record, passed, expiries>>

Next ==
    \/ \E c \in Clients : Connect(c) \/ Reclaim(c) \/ Complete(c) \/ Lock(c) \/ Unlock(c) \/ Expire(c) \/ Forget(c)
    \/ GraceEnd
    \/ Crash

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* Properties                                                              *)
(***************************************************************************)
TypeOK ==
    /\ record \subseteq Clients
    /\ complete \subseteq confirmed
    /\ confirmed \subseteq Clients
    /\ holder \in Clients \cup {None}
    /\ claim \in [Clients -> {"none", "holds", "stale"}]

\* One client at most holds the lock, and the server knows which.
OneHolder == \A c \in Clients : claim[c] = "holds" => holder = c

\* A client that holds the lock has held it without a break: nobody else
\* was given it in between.  A client that lost it was told.
Unbroken == \A c \in Clients : claim[c] = "holds" => ~passed[c]

\* A client that holds the lock can take it back after a restart.
Recorded == \A c \in Clients : claim[c] = "holds" => c \in record
=============================================================================
