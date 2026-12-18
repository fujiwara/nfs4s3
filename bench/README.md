# The benchmark on EC2

What is measured and why is in [docs/bench-plan.md](../docs/bench-plan.md). This is how to run it.

| | |
|---|---|
| `terraform/` | the VPC, the two instances, the bucket and EFS |
| `run.sh` | drives a run from the local machine, through Systems Manager |
| `profiles/` | the sizes and the targets of a run: `smoke.env`, `full.env`, `variations.env` |
| `fio/` | the fio job files; the sizes come from the profile |
| `remote/` | what runs on the instances: `targets.sh` says what each target is |
| `summarize.py` | turns the results into tables |
| `results/` | one directory per run |

## A run

```console
$ export AWS_PROFILE=...
$ terraform -chdir=bench/terraform apply
$ bench/run.sh smoke                # about half an hour: does every step work?
$ bench/run.sh full                 # the run of the plan
$ bench/run.sh variations           # the settings of nfs4s3 that the plan varies
$ terraform -chdir=bench/terraform destroy
```

The instances cost by the hour, so the first run is `smoke`: every target and every step of the full run, with files of 128 MiB, jobs of 5 seconds, 200 small files and one repetition. Its numbers mean little; it shows what fails before hours are paid for. A target that fails is reported at the end and the others still run.

`run.sh` prints at its start how long the jobs with a fixed time take: 38 minutes per target in `full`, 4.5 hours for its seven targets. What is bounded by size comes on top and is not known before the first run; the source tree on `nfs4s3`, where every file is a commit or two, may well be the longest step. `smoke` says how long each target took, which is the base to estimate from.

`TARGETS="nfs4s3 zerofs-nfs" bench/run.sh smoke` runs only those targets, for example the ones that failed. To make a run longer, copy a profile and change it: `RUNTIME`, `SEQ_MB`, `SMALL_FILES` and `REPEAT` are what the time depends on, and `TARGETS` is the list of targets. `DRY_RUN=1 bench/run.sh smoke` prints what would run where, without AWS.

The instances shut themselves down 12 hours after their first boot (`max_hours`), so that a run that was forgotten stops costing. After that, `terraform destroy` and `apply` again: the local disk of the server does not come back.

`run.sh` creates nothing in AWS but objects in the bucket of the run, which expire after a day.

## What a run does

For each target, one after the other:

1. The server starts the program of the target on a new file system (`nfs4s3`, ZeroFS; nothing for EFS, Mountpoint and the local volume).
2. The client mounts it and runs what writes: sequential writes, random writes with and without `fsync`, small files, a source tree.
3. The server is stopped and started with empty local directories, and the time of the start is noted.
4. The client mounts again and reads what was written: random reads, a sequential read that is the cold one, the same again warm.
5. The server is stopped; `nfs4s3 fsck --verify-data` checks what is in the bucket.

Mountpoint runs only what creates and reads whole files. On EFS the jobs are bounded by size and run once, because it charges by the byte.

## Not tried yet

The workloads and the summary were tried locally, in a container with Ubuntu 26.04 and its fio 3.41, on a local directory. Everything that needs the instances was not: the commands through Systems Manager, the start of the servers under systemd, the mounts, ZeroFS taking its credentials from the role of the instance, the 9p module of the AWS kernel, Mountpoint. That is what the `smoke` run is for.
