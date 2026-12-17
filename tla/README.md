# Protocols, model-checked

Parts of nfs4s3 whose correctness depends on the order of steps across a restart, written in [TLA+](https://lamport.azurewebsites.net/tla/tla.html) with what they are meant to guarantee stated as properties. [TLC](https://github.com/tlaplus/tlaplus) checks each property over every behavior of its model: every order of the steps of the clients and the server, and the server going away at every step.

```console
$ make test-tla           # every configuration
$ tla/check.sh Replay     # those of one module
```

`check.sh` fetches the pinned TLC release once and holds it to its checksum; it needs Java 11 or later (`mise.toml`).

`<Module>.cfg` and `<Module>.<name>.cfg` must hold. `<Module>.fails.cfg` is a configuration that is known to be wrong, which TLC must find violated: it shows that the properties are ones the model can break, and what the design beside it is for.

## The models

| Specification | Of | Configurations |
|---|---|---|
| [`Replay.tla`](Replay.tla) | A call that is not idempotent (remove, rename, link, mkdir), sent again by its client after the server restarted | see below |

### Replay

Two clients create and remove one name. The server executes a call, which commits its change, and answers then. A client that loses its connection sends the call it waits for again.

The properties:

- `EffectOnce`: a call changes the directory once at most, however often it is sent.
- `ReplyMatches`: a client is told that its call succeeded exactly when the call made its change.

| Configuration | Server | Result |
|---|---|---|
| `Replay.fails.cfg` | replies in memory, can go away at any step: nfs4s3 before it stored replies | violated |
| `Replay.drain.cfg` | replies in memory, only ever stopped after the calls in progress were answered: `--shutdown-timeout` | holds |
| `Replay.cfg` | the reply of a call stored in the commit of its change, going away at any step: nfs4s3 as it is ([ADR 0018](../docs/ADR/0018-repeated-requests.md)) | holds |

The violations that TLC finds for `Replay.fails.cfg`:

- `ReplyMatches`: a client creates a name, the server goes away after the commit, the call is executed again and the client is told that the name exists. This is the error an application saw.
- `EffectOnce`: client `a` creates a name and client `b` removes it, the server goes away before it answers either, and the call of `a` is executed again: the name that `b` removed is back. With the calls the other way round, a repeated remove deletes what another client created meanwhile.

`Replay.cfg` stores a reply only for a call that changed the directory. That is enough: a call that failed and is executed again changed nothing the first time, and its client was told nothing.

## What the models are not

They are models of the design, written by hand, and nothing holds the code to them. Tests state the same behavior of the code: `TestRepeatAfterRestart` in `internal/nfs4` (a call sent again after a restart is answered and not executed again) and `TestDrain` in `internal/rpc` (calls in progress are answered when the server stops).
