#!/bin/sh
# Fixture-only native cgroup attestation. No configurable cgroup source.
set -eu
role=$1
expected=$2
expected_uid=$3
shift 3
memory=$(cat /sys/fs/cgroup/memory.max)
swap=$(cat /sys/fs/cgroup/memory.swap.max)
cpu=$(cat /sys/fs/cgroup/cpu.max)
pids=$(cat /sys/fs/cgroup/pids.max)
[ "$memory" = "$expected" ] && [ "$swap" = 0 ] && [ "$cpu" = '200000 100000' ] && [ "$pids" = 64 ] || {
    printf 'FAIL native protection precondition role=%s memory=%s swap=%s cpu=%s pids=%s\n' "$role" "$memory" "$swap" "$cpu" "$pids" >&2
    exit 1
}
[ "$(id -u)" = "$expected_uid" ]
[ "$(awk '/^NoNewPrivs:/ {print $2}' /proc/self/status)" = 1 ]
expected_caps=0000000000000000
[ "$role" != postfix ] || expected_caps=00000000000000cb
[ "$(awk '/^CapEff:/ {print $2}' /proc/self/status)" = "$expected_caps" ]
awk '$2 == "/" && $4 ~ /(^|,)ro(,|$)/ {found=1} END {exit !found}' /proc/mounts
[ "$(ls /sys/class/net)" = lo ]
printf 'native_protection_attested role=%s memory=%s swap=%s cpu=%s pids=%s\n' "$role" "$memory" "$swap" "$cpu" "$pids" > /run/protection-native
cat /run/protection-native
sh /fixture/native-cpu.sh > /run/protection-cpu-start
if [ "$role" = freshclam ] || [ "$role" = clamav-missing ]; then
    # Preserve the short-lived updater's peak before its cgroup disappears.
    # Daemons below exec directly, preserving the real master as PID 1.
    result=0
    "$@" || result=$?
    printf 'native_protection_updater_peak=%s\n' "$(cat /sys/fs/cgroup/memory.peak)"
    cat /sys/fs/cgroup/memory.events
    # Emit both snapshots together, so bounded log tails retain the interval.
    cat /run/protection-cpu-start
    sh /fixture/native-cpu.sh
    exit "$result"
fi
exec "$@"
