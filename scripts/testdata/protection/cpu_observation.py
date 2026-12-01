"""Strict bounded native CPU snapshots and interval deltas, without thresholds."""
PREFIX = "native_protection_cpu "
COUNTERS = ("usage_usec", "user_usec", "system_usec", "nr_periods", "nr_throttled", "throttled_usec")
FIELDS = ("uptime_usec", *COUNTERS)


def snapshot(text):
    if len(text) > 4096 or not text.startswith(PREFIX):
        raise ValueError("invalid CPU snapshot framing")
    values = {}
    for field in text[len(PREFIX):].split():
        name, separator, value = field.partition("=")
        if not separator or name not in FIELDS or name in values:
            raise ValueError("invalid or duplicate CPU field")
        if not value.isascii() or not value.isdecimal() or len(value) > 20:
            raise ValueError("CPU fields require unsigned decimal integers")
        number = int(value)
        if number > 2**64 - 1:
            raise ValueError("CPU field exceeds uint64")
        values[name] = number
    if set(values) != set(FIELDS):
        raise ValueError("missing CPU fields")
    return values


def pair(text):
    lines = [line for line in text.splitlines() if line.startswith(PREFIX)]
    if len(lines) != 2:
        raise ValueError("expected exactly two CPU snapshots")
    return snapshot(lines[0]), snapshot(lines[1])


def interval(start, end):
    if any(end[name] < start[name] for name in FIELDS):
        raise ValueError("CPU counter or clock went backwards")
    elapsed = end["uptime_usec"] - start["uptime_usec"]
    delta = {name: end[name] - start[name] for name in COUNTERS}
    return {"start": start, "end": end, "delta": delta, "elapsed_usec": elapsed,
            "clock": "proc-uptime", "clock_resolution_usec": 10000,
            "mean_cores": delta["usage_usec"] / elapsed if elapsed else None}
