------------------------------- MODULE Replay -------------------------------
(***************************************************************************)
(* A request that a client sends again after the server restarted.         *)
(*                                                                         *)
(* A server executes a call, which makes its change durable, and answers   *)
(* then.  A client that gets no answer, because the server went away,      *)
(* sends the call again to the next instance.  For a call that is not      *)
(* idempotent (remove, rename, link, mkdir: here "remove" and "create" of  *)
(* a name) the next instance must not execute it a second time.            *)
(*                                                                         *)
(* The model compares three servers:                                       *)
(*                                                                         *)
(*   - one that keeps its replies in memory only and can go away at any    *)
(*     step (Crashes): nfs4s3 when it is killed, or when a stop does not   *)
(*     wait for the calls in progress;                                     *)
(*   - the same server when it only ever stops after the calls in progress *)
(*     were answered (Stops): --shutdown-timeout;                          *)
(*   - one that stores the reply of a call in the commit of its change     *)
(*     (Persist): a persistent session, which nfs4s3 does not have.        *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS Clients,      \* each makes one call at a time, as one session slot does
          Names,        \* the names of one directory
          MaxCalls,     \* calls per client
          MaxRestarts,
          Persist,      \* the reply of a call that changes the directory is stored with the change
          Crashes,      \* the server may go away at any step
          Stops,        \* the server may be stopped once no call is in progress
          None

Ops == [kind : {"create", "remove"}, name : Names]
Ids == Clients \X (1..MaxCalls)

VARIABLES dir,       \* the names that exist: durable
          durable,   \* per client, the stored reply: durable
          mem,       \* per client, the last reply: in memory
          stage,     \* per client, the call the server is executing
          request,   \* per client, the call on its way to the server
          reply,     \* per client, the reply on its way back
          client,    \* per client, what it is doing
          effects,   \* per call, how often it changed the directory
          got,       \* per call, the result its client was given
          restarts

vars == <<dir, durable, mem, stage, request, reply, client, effects, got, restarts>>

Init ==
    /\ dir = {}
    /\ durable = [k \in Clients |-> None]
    /\ mem = [k \in Clients |-> None]
    /\ stage = [k \in Clients |-> None]
    /\ request = [k \in Clients |-> None]
    /\ reply = [k \in Clients |-> None]
    /\ client = [k \in Clients |-> [calls |-> 0, waiting |-> FALSE, op |-> None, resend |-> FALSE]]
    /\ effects = [id \in Ids |-> 0]
    /\ got = [id \in Ids |-> None]
    /\ restarts = 0

CurrentId(k) == <<k, client[k].calls>>

\* What a call finds, and what it leaves.
Result(op) ==
    IF op.kind = "create"
    THEN IF op.name \in dir THEN "exist" ELSE "ok"
    ELSE IF op.name \in dir THEN "ok" ELSE "noent"

Apply(op) ==
    IF Result(op) # "ok" THEN dir
    ELSE IF op.kind = "create" THEN dir \cup {op.name} ELSE dir \ {op.name}

(***************************************************************************)
(* The client                                                              *)
(***************************************************************************)
Call(k, op) ==
    /\ ~client[k].waiting
    /\ client[k].calls < MaxCalls
    /\ client' = [client EXCEPT ![k] = [calls |-> @.calls + 1, waiting |-> TRUE, op |-> op, resend |-> FALSE]]
    /\ request' = [request EXCEPT ![k] = [id |-> <<k, client[k].calls + 1>>, op |-> op]]
    /\ UNCHANGED <<dir, durable, mem, stage, reply, effects, got, restarts>>

\* After it lost its connection, the client sends the call it waits for
\* again, as the same call: same session, slot and sequence number.
Resend(k) ==
    /\ client[k].waiting
    /\ client[k].resend
    /\ client' = [client EXCEPT ![k].resend = FALSE]
    /\ request' = [request EXCEPT ![k] = [id |-> CurrentId(k), op |-> client[k].op]]
    /\ UNCHANGED <<dir, durable, mem, stage, reply, effects, got, restarts>>

Deliver(k) ==
    /\ reply[k] # None
    /\ reply' = [reply EXCEPT ![k] = None]
    /\ IF client[k].waiting /\ reply[k].id = CurrentId(k)
       THEN /\ got' = [got EXCEPT ![reply[k].id] = reply[k].result]
            /\ client' = [client EXCEPT ![k].waiting = FALSE]
       ELSE UNCHANGED <<got, client>>
    /\ UNCHANGED <<dir, durable, mem, stage, request, effects, restarts>>

(***************************************************************************)
(* The server                                                              *)
(***************************************************************************)
\* A call the server has the reply of is answered from the cache, as the
\* reply cache of a session does.  Any other is executed.
Receive(k) ==
    /\ request[k] # None
    /\ stage[k] = None
    /\ request' = [request EXCEPT ![k] = None]
    /\ IF mem[k] # None /\ mem[k].id = request[k].id
       THEN /\ reply' = [reply EXCEPT ![k] = mem[k]]
            /\ UNCHANGED stage
       ELSE /\ stage' = [stage EXCEPT ![k] = [id |-> request[k].id, op |-> request[k].op, done |-> FALSE, result |-> None]]
            /\ UNCHANGED reply
    /\ UNCHANGED <<dir, durable, mem, client, effects, got, restarts>>

\* The commit: the change is durable, and with Persist so is the reply, in
\* the same step.  A call that changes nothing commits nothing.
Execute(k) ==
    /\ stage[k] # None
    /\ ~stage[k].done
    /\ LET op == stage[k].op
           id == stage[k].id
           res == Result(op)
       IN /\ dir' = Apply(op)
          /\ effects' = [effects EXCEPT ![id] = IF res = "ok" THEN @ + 1 ELSE @]
          /\ mem' = [mem EXCEPT ![k] = [id |-> id, result |-> res]]
          /\ durable' = IF Persist /\ res = "ok"
                        THEN [durable EXCEPT ![k] = [id |-> id, result |-> res]]
                        ELSE durable
          /\ stage' = [stage EXCEPT ![k].done = TRUE, ![k].result = res]
    /\ UNCHANGED <<request, reply, client, got, restarts>>

Answer(k) ==
    /\ stage[k] # None
    /\ stage[k].done
    /\ reply' = [reply EXCEPT ![k] = [id |-> stage[k].id, result |-> stage[k].result]]
    /\ stage' = [stage EXCEPT ![k] = None]
    /\ UNCHANGED <<dir, durable, mem, request, client, effects, got, restarts>>

\* The next instance knows what was durable.
Restarted ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ mem' = IF Persist THEN durable ELSE [k \in Clients |-> None]
    /\ stage' = [k \in Clients |-> None]
    /\ request' = [k \in Clients |-> None]
    /\ UNCHANGED <<dir, durable, effects, got>>

\* The server goes away at any step.  What was on the way is lost.
Crash ==
    /\ Crashes
    /\ Restarted
    /\ reply' = [k \in Clients |-> None]
    /\ client' = [k \in Clients |-> [client[k] EXCEPT !.resend = client[k].waiting]]

\* The server is stopped: it reads no more calls, and goes when those in
\* progress were answered.  The answers reach their clients.
Stop ==
    /\ Stops
    /\ \A k \in Clients : stage[k] = None
    /\ Restarted
    /\ UNCHANGED reply
    /\ client' = [k \in Clients |-> [client[k] EXCEPT !.resend = client[k].waiting /\ reply[k] = None]]

Next ==
    \/ \E k \in Clients, op \in Ops : Call(k, op)
    \/ \E k \in Clients : Resend(k) \/ Deliver(k) \/ Receive(k) \/ Execute(k) \/ Answer(k)
    \/ Crash
    \/ Stop

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* What a client may rely on                                               *)
(***************************************************************************)
TypeOK ==
    /\ dir \subseteq Names
    /\ restarts \in 0..MaxRestarts
    /\ \A id \in Ids : effects[id] \in Nat /\ got[id] \in {None, "ok", "exist", "noent"}

\* A call changes the directory once at most, however often it is sent.
EffectOnce == \A id \in Ids : effects[id] <= 1

\* A client is told that its call succeeded exactly when the call made its
\* change: not "no such file" for the file it removed itself.
ReplyMatches == \A id \in Ids : got[id] # None => ((got[id] = "ok") <=> (effects[id] = 1))

=============================================================================
