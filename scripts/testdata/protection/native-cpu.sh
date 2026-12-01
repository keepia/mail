#!/bin/sh
# Fixed native cgroup source; /proc/uptime has 10 ms resolution.
set -eu
awk '
  FNR == NR {
    split($1, seconds, ".")
    printf "native_protection_cpu uptime_usec=%.0f", seconds[1] * 1000000 + seconds[2] * 10000
    next
  }
  $1 ~ /^(usage_usec|user_usec|system_usec|nr_periods|nr_throttled|throttled_usec)$/ {
    printf " %s=%s", $1, $2
  }
  END { printf "\n" }
' /proc/uptime /sys/fs/cgroup/cpu.stat
