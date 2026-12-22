#!/bin/bash
# Notes every two seconds how much memory the main process of a unit has
# (VmRSS) and the most it had since its start (VmHWM), in kB, with the time.
#
#   memory.sh UNIT FILE
set -u
unit=$1 file=$2
while sleep 2; do
    pid=$(systemctl show --property=MainPID --value "$unit")
    test "${pid:-0}" != 0 || continue
    awk -v now="$(date +%s)" '
        /^VmRSS:/ { rss = $2 }
        /^VmHWM:/ { hwm = $2 }
        END { if (rss) printf "%s\t%s\t%s\n", now, rss, hwm }' "/proc/$pid/status" 2>/dev/null >>"$file"
done
