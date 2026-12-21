# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import time

from shared.observe import match


def check_quiet(batch):
    if batch:
        raise RuntimeError("Unexpected response between MQTT trials")


def drain(sent, writes, collect, require_responses, beyond=()):
    """Keep overloaded points separate. Exclude these writes from delivery."""
    before, _ = match(sent, writes, 0)
    tail = list(beyond)
    # Both Node-RED flows issue one HTTP write per input. A quiet
    # interval alone cannot distinguish an empty queue from a stall.
    pending = set(sent) if require_responses else set()
    pending.difference_update((w["Path"], w["Value"]) for w in writes + tail)
    for _ in range(120):
        time.sleep(1)
        batch = collect()
        if not batch and not pending:
            break
        pending.difference_update((w["Path"], w["Value"]) for w in batch)
        tail.extend(batch)
    else:
        raise TimeoutError("writer did not drain before next point")
    after, stats = match(sent, writes + tail, 0)
    if stats["foreign"]:
        raise RuntimeError("Unexpected response while draining MQTT trial")
    return {
        "extra": len(after) - len(before),
        "tail_responses": len(tail),
        "missing": len(sent) - len(after),
        "total_errors": stats["errors"],
    }
