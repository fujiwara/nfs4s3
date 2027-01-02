# ADR 0071: The model of the client records tests the server

Date: 2027-01-02

## Context

A model says which orders of the steps are safe, and says nothing about the code. What joins the two is tests written by hand: a sequence that a model finds becomes a test of that sequence ([ADR 0017](0017-tla-models.md)). Such a test covers the orders that somebody thought of.

goint 0.4.0 chooses runs of a model for a test (`mbt.Histories`): it visits every state, and chooses runs in which each pair of facts about a state meets each action. A comment in the model says which calls the code must refuse (`//goint:refuses`) and what it must answer (`//goint:answer`). The test makes each step happen in the code and compares the code with the state of the model after it.

A test can only follow a model whose steps it can make happen one at a time. Of the nine models, that of the client records (`models/clients.qnt`) has steps that are what a client or the clock does. The others have steps inside the commit loop, a flush or the garbage collection, which the code would have to stop at.

## Decision

**The server is tested against the runs of `clients_base`**, beside the tests written by hand. goint is a dependency of the tests for that; it brings no other module.

- The test (`TestRecordsFollowTheModel`) starts a server for each run. A client of the model is a client with a session, and the lock of the model is an open of one file that denies every other open. After every step the test compares the records in the store, the clients with a session, those that said they have nothing more to reclaim, those that reclaimed, who has the file, the grace period, and the records that are to be deleted.
- The model says that the server refuses the lock to a client that has not said it is done reclaiming, in the grace period, and while another holds it, and whether a reclaim is granted.
- The runs of the test are fewer than those of the model (`historyStep`): a client does something only when no record is to be deleted. The server answers no request before those records are gone, whatever the request asks for, so the test could not make a client be answered in between. A lease that runs out, the end of the grace period, the deletion of one record and a restart happen in every order.
- A lease that runs out, the end of the grace period and the deletion of a record are made to happen in the server directly, since each is one step of the model and the server does them in one go on the clock. The server does not look at the leases on the clock in this test.

## Checked

The model has 6,392 states as before, and its configurations and mutants come out as before. goint chooses 118 runs with 1,762 steps; the test takes six seconds.

Fourteen mistakes were made in the server, one at a time:

| | Mistakes |
|---|--:|
| Found by this test and by tests written by hand | 10 |
| Found by this test alone | 1 |
| Found by the tests written by hand alone | 1 |
| Found by none, and the server does the same with them | 2 |

- This test alone: a client with a session counts as one that should have a record. A client that comes back in the grace period, reclaims nothing and does not say that it is done keeps its record when the time of the grace period is up. No test written by hand has that order.
- The tests by hand alone: a request is answered while a record is to be deleted. The runs of this test have no such request, as said above; `TestGrantWaitsForTheRecordOfAnExpiredClient` and `TestGrantWaitsForTheRecordsAfterGrace` hold back the upload to see it.

## Not verified

- The way from the clock to a lease that runs out is not in this test; the tests of the leases have it.
- What a client believes about the lock (`claim`, `passed`) is not compared: the test has clients that do what the model says.
- The other models were not tried with code. Five of them give runs as they are (`save`, `pending`, `early`, `lazy`, `clients`); `replay` has a map that the runs cannot hold; `gc`, `snapshot` and `takeover` were not tried.
