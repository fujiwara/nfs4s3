# ADR 0069: The models are in Quint and checked by goint

Date: 2026-12-31

## Context

The models of what depends on the order of steps ([ADR 0017](0017-tla-models.md), [ADR 0020](0020-more-models.md)) were nine TLA+ modules with 57 configurations, checked by TLC: sixteen minutes on sixteen cores, and Java on every machine that checks them.

[goint](https://github.com/ymmt2005/goint) is a model checker for [Quint](https://quint-lang.org/) in one program. Like TLC it visits every state that a model reaches. It compares states in full and not by a fingerprint, and it fails a check when a property is one that nothing shows to be breakable.

## Decision

**The models are Quint specifications in `models/`, and `goint check` checks them.** `tla/` is gone. This replaces the first decision of ADR 0017, the language and the checker; what is modelled, and that a model keeps the way that is wrong, stay.

- A specification is a module with constants. A configuration is a module that gives them values: `<module>_base` for the TLC configuration `<Module>.cfg`, `<module>_<name>` and `<module>_<name>_fails` for the others. `goint.yaml` lists them, and for one that must fail the property that is violated.
- A property that no configuration breaks has a mutant: a mistake of a line, as a comment above that line, with which goint must find the property violated. goint refuses a list in which a property has neither.
- `models/check.sh` builds goint from a pinned commit of its main branch, which has the mutants in comments and no release yet. `make test-models` runs it, and CI in three jobs.
- The names of the configurations in the code and the documents are the new ones. The ADRs before this one name the TLA+ files, which are in the history of the repository.

### What the translation changed

The models are the same: every action, guard and property was translated one for one, and the states were compared (below). Three things differ.

- **`OneWriter` of `Takeover` is gone.** It said that two processes that write do not have the same head for their own. The head that a process takes for its own has the name of that process in it, so the property could not be false, whatever the model did: goint asked for something that breaks it, and nothing can. What it was meant to say is `ownGeneration`.
- **Nineteen mutants are new.** TLC stops at the first property that is violated, so a configuration that must fail showed one property to be breakable. `goint.yaml` names every property that such a configuration is known to break, and sixteen mutants are for the properties that none of them breaks: `TypeOK` of the eight modules that have one; `OwnGeneration` and `GenerationGrows` of `Takeover`, with one mutant; `Recorded` of `Gc`; `Recorded` and `OneHolder` of `Clients`; `ClosedDurable` of `Lazy`; `Quiet` of `Pending`; `ReferredIsStored` of `Save`; `NoDangling` of `Snapshot`. Three are a second way to break a property that a configuration breaks too.
- What may be nothing (`None` in TLA+) is a value of the same type that stands for nothing, or a type with two cases.

## What was measured

On one machine with sixteen cores, TLC 1.7.4 on the TLA+ modules of the commit before this one, and goint at `69d57d4` on the Quint modules:

| | TLC | goint |
|---|---:|---:|
| Configurations that hold: states found | 55,715,809 in 23 | the same number in each of the 23 |
| Configurations that must fail | 34 violated | 34 violated, the same property in each |
| All configurations | 961 s | 298 s, with the mutants |
| Memory at most | not measured | 2.7 GB |

The largest configuration has 10.4 million states (`takeover_chain_standby`).

How a specification is written matters more for goint than for TLC. `gc_base` took 95 s when the step chose a flush, two files, a segment and a set of flushes before all its actions, since every action was then tried with every choice; it takes 5 s with each value chosen by the actions that use it (TLC: 18 s).

## What was not verified

- The counterexamples of the configurations that must fail were not compared with those of TLC, only the property that is violated. For `Early` the two were the same steps.
- The Quint specifications were not checked with the tools of Quint itself (`quint verify --backend=tlc`): its TLC backend did not start on the machine of the translation. That the two checkers agree rests on the comparison above, of TLC on the TLA+ and goint on the Quint.
- goint is young, and nothing here checked goint itself. A mistake in it that hides a violation would be found by the configurations and mutants that must fail only if it hides those too.
- The time on the runners of CI, which have four cores.
- `mbt`, the package of goint that replays the runs of a specification against Go code, was not tried. The tests of the sequences that the models found are written by hand, as before.
