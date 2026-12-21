# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Container driver. Standard output is a stream of JSON records."""

import json
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPConnection
from threading import local
from time import time_ns as now

from tools.loadgen import message

import model
from scalability.drain import check_quiet, drain
from shared.client import Publisher, collect, emit, path, pause, stored
from shared.flows import deploy
from shared.observe import NS, match, percentile, split_responses, summarize


class Load:
    def __init__(self, system, count):
        self.count = count
        self.http_calls = 0
        self.system = system
        self.pub = None if system == "patch" else Publisher()
        self.pool = ThreadPoolExecutor(24)
        self.local = local()

    def patch(self, key):
        if not hasattr(self.local, "session"):
            self.local.session = HTTPConnection("aas-env", 8081, timeout=15)
        start = now()
        self.local.session.request(
            "PATCH", key[0], json.dumps(key[1]), {"Content-Type": "application/json"}
        )
        response = self.local.session.getresponse()
        response.read()
        return start, 200 <= response.status < 300

    def warm(self):
        # Both ends of the configured range must work before each sweep.
        for i in sorted({0, self.count - 1}):
            payload = message(i, now(), 256, b"x" * 256)
            key = path(model.name(i)), json.loads(payload)["value"]
            for _ in range(360):
                if self.pub:
                    self.pub.send(model.topic(i), payload)
                else:
                    self.patch(key)
                time.sleep(0.5)
                if (
                    key in match({key: 0}, collect(), now())[0]
                    and stored(model.name(i)) == key[1]
                ):
                    break
            else:
                if self.count == 1:
                    raise RuntimeError(f"No canary for {self.system} {i}")
                emit("unavailable", mapping=i, attempts=360)
                return False
        time.sleep(1)
        start = now()
        time.sleep(2)
        emit("idle", start=start, end=now())
        collect()  # Discard only the remaining warm-up traffic.
        return True

    def point(self, work, rate, duration, size, trial):
        # Allow local TCP ports to be reused before another burst.
        if self.system in ("nodered", "rwth"):
            calls = rate * duration * (2 if self.system == "rwth" else 1)
            if self.http_calls and self.http_calls + calls > 28000:
                time.sleep(65)
                self.http_calls = 0
            self.http_calls += calls
        refs, scheduled, sent, futures = {}, {}, {}, {}
        pad = b"x" * size
        check_quiet(collect())
        if self.pub:
            self.pub.seen.clear()
        start = now() + 100_000_000
        end = start + duration * NS
        for seq in range(rate * duration):
            deadline = start + seq * NS // rate
            i = seq % self.count
            pause(deadline)
            at = now()
            payload = message(seq, at, size, pad)
            key = path(model.name(i)), json.loads(payload)["value"]
            scheduled[key] = deadline
            if self.pub:
                topic = model.topic(i)
                sent[key] = at
                refs[topic, payload] = self.pub.send(topic, payload)
            else:
                futures[key] = self.pool.submit(self.patch, key)
        pause(end + NS)
        writes, beyond = split_responses(collect(), end)
        if self.pub:
            arrival = [self.pub.seen.get(k) for k in refs]
            input_errors = sum(not x.is_published() for x in refs.values())
            gaps = arrival.count(None)
            lost = self.pub.lost.is_set()
            reference_last = max(filter(None, arrival), default=0)
            reference99 = (
                percentile([a - t for a, t in zip(arrival, sent.values()) if a], 0.99)
                or 0
            )
        else:
            status = [f.result() for f in futures.values()]
            sent = {k: f.result()[0] for k, f in futures.items()}
            input_errors = sum(not ok for _, ok in status)
            gaps = lost = reference_last = reference99 = 0
        lag = [sent[k] - d for k, d in scheduled.items()]
        stats = summarize(sent, writes, start, end)
        if stats["foreign"]:
            raise RuntimeError("Unexpected value or unfinished previous MQTT trial")
        # Exclude an input-limited point even if all delayed requests eventually succeed.
        valid = not (
            input_errors
            or gaps
            or lost
            or max(lag) > 50_000_000
            or percentile(lag, 0.99) > 20_000_000
            or reference_last > end + 50_000_000
            or reference99 > 20_000_000
        )
        last = list(sent)[-1]
        final = stored(model.name(self.count - 1)) == last[1]
        emit(
            "points",
            work=work,
            rate=rate,
            bytes=size,
            trial=trial,
            valid=valid,
            gaps=gaps,
            input_errors=input_errors,
            lag99=percentile(lag, 0.99),
            lagmax=max(lag),
            reference99=reference99,
            disconnected=bool(lost),
            reference_late=max(0, reference_last - end),
            final=final,
            **stats,
        )
        if work == "latency":
            first, _ = match(sent, writes, end)
            for i, (k, t) in enumerate(sent.items()):
                emit(
                    "samples",
                    protocol="mqtt",
                    bytes=size,
                    trial=trial,
                    seq=i,
                    start=t,
                    ack=first.get(k),
                )
        if beyond or stats["success"] < len(sent):
            emit(
                "drain",
                work=work,
                rate=rate,
                bytes=size,
                trial=trial,
                **drain(
                    sent,
                    writes,
                    collect,
                    self.system in ("nodered", "rwth", "patch"),
                    beyond,
                ),
            )
        return valid, stats["success"] / len(sent)

    def sweep(self, quick):
        if not self.warm():
            return
        duration = 2 if quick else 4
        for trial in range(1, 2 if quick else 3):
            self.point("scale", self.count, duration, 256, trial)
        if self.count > 1:
            return
        for trial in range(1, 2 if quick else 4):
            for size in (256, 16384):
                self.point("latency", 10, min(3, duration), size, trial)
        if quick:
            self.point("hot", 100, 2, 256, 1)
            return
        from throughput.sweep import sweep

        sweep(self.point, duration)


if __name__ == "__main__":
    system, profile, n = sys.argv[1:4]
    protocols = profile.split(",")
    count = int(n)
    if system == "aimc10":
        from adapters.nodered_dmp import aimc_1_0

        model.repo.post_submodel(aimc_1_0(model.scenario))
    elif system == "setup":
        model.setup(protocols, count)
    else:
        if system == "rwth":
            from shared.flows import generated

            generated(json.load(sys.stdin))
        if system == "nodered":
            deploy(protocols, count)
        quick = sys.argv[4] == "quick"
        if profile == "mqtt":
            load = Load(system, count)
            load.sweep(quick)
            if load.pub:
                load.pub.close()
        else:
            from latency.devices import run

            run(protocols, quick)
