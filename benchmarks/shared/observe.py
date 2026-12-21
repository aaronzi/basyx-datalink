# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import math

NS = 10**9


def percentile(values, fraction):
    if values:
        return sorted(values)[math.ceil(len(values) * fraction) - 1]


def match(sent, writes, end):
    """Match exact (target, value) pairs. Keep only the first successful response."""
    first = {}
    errors = duplicates = foreign = late = 0
    for w in sorted(writes, key=lambda x: x["At"]):
        key = w["Path"], w["Value"]
        success = 200 <= w["Status"] < 300
        if not success:
            errors += 1
        if key not in sent:
            foreign += 1
            continue
        if not success:
            continue
        if key in first:
            duplicates += 1
        else:
            first[key] = w["At"]
            late += w["At"] > end
    return first, {
        "success": len(first),
        "late": late,
        "errors": errors,
        "duplicates": duplicates,
        "foreign": foreign,
    }


def summarize(sent, writes, start, end):
    first, stats = match(sent, writes, end)

    def pending(t):
        return sum(at <= t for at in sent.values()) - sum(
            at <= t for at in first.values()
        )

    half = pending((start + end) // 2)
    last = pending(end)
    return dict(
        stats, sent=len(sent), start=start, end=end, mid_pending=half, end_pending=last
    )


def split_responses(batch, end):
    """Use observer time even if the driver wakes up late."""
    window, tail = [], []
    for w in batch:
        (window if w["At"] <= end + NS else tail).append(w)
    return window, tail
