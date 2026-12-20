## Every round, in seconds

| Round | Port answers after | longest read | longest open | longest append | longest create | longest rename | longest remove | operations | failed |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 01-idle-restart | 0.79 | 0.08 |  |  | 3.12 |  | 0.04 | 3 | 0 |
| 02-idle-restart | 0.67 | 0.09 |  |  | 3.13 |  | 0.04 | 3 | 0 |
| 03-idle-standby | 0.45 | 0.07 |  |  | 3.13 |  | 0.04 | 3 | 0 |
| 04-idle-standby | 0.45 | 0.10 |  |  | 3.13 |  | 0.04 | 3 | 0 |
| 05-idle-standby | 0.45 | 0.09 |  |  | 3.14 |  | 0.04 | 3 | 0 |
| 06-read-restart | 0.59 | 3.13 | 3.07 |  |  |  |  | 54679 | 0 |
| 07-read-restart | 0.59 | 3.15 | 3.08 |  |  |  |  | 54585 | 0 |
| 08-read-standby | 0.48 | 3.14 | 3.04 |  |  |  |  | 55152 | 0 |
| 09-read-standby | 0.48 | 3.15 | 3.05 |  |  |  |  | 54818 | 0 |
| 10-read-standby | 0.48 | 3.17 | 3.06 |  |  |  |  | 54517 | 0 |
| 11-readwrite-restart | 1.90 | 3.08 | 3.03 | 3.22 | 3.27 | 0.11 | 0.14 | 55751 | 0 |
| 12-readwrite-restart | 1.80 | 3.08 | 3.04 | 3.19 | 0.36 | 0.14 | 3.09 | 53041 | 0 |
| 13-readwrite-standby | 1.45 | 3.11 | 3.07 | 3.28 | 3.31 | 0.15 | 0.19 | 56080 | 0 |
| 14-readwrite-standby | 1.55 | 3.11 | 3.08 | 3.22 | 3.30 | 0.17 | 0.14 | 55348 | 0 |
| 15-readwrite-standby | 1.45 | 3.11 | 3.07 | 3.26 | 0.38 | 3.14 | 0.17 | 55812 | 0 |

## By what the client does, in seconds

From the kill until the operation that waited longest had ended; all rounds of a kind.

| Client | Server | Port answers after | The client goes on after |
|---|---|---|---|
| idle | restart | 0.79, 0.67 | 3.41, 3.41 |
| idle | standby | 0.45, 0.45, 0.45 | 3.42, 3.42, 3.42 |
| read | restart | 0.59, 0.59 | 3.14, 3.15 |
| read | standby | 0.48, 0.48, 0.48 | 3.15, 3.15, 3.18 |
| readwrite | restart | 1.90, 1.80 | 3.10, 3.15 |
| readwrite | standby | 1.45, 1.55, 1.45 | 3.28, 3.29, 3.22 |

## An operation without a takeover, median in milliseconds

- read: 0.4
- open: 0.7
- append: 76.7
- create: 153.6
- rename: 76.1
- remove: 77.3

## Checks

- no operation failed
- 10 appended files read back and compared
- fsck: 0 problems
