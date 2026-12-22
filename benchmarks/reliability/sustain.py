# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Run in the #62 driver and retire MQTT receipts in one-second batches."""

import json
import sys
import time
from array import array
from concurrent.futures import ThreadPoolExecutor
from threading import Event
from time import time_ns as now

import model
import requests
from benchmark import Load
from shared.client import Publisher, base, collect, emit, path, pause
from shared.observe import NS
from tools.loadgen import message

COUNT = 1000
PAD = b"x" * 256
FIELDS = (
    "datalink_writes_",
    "datalink_queue_",
    "go_goroutines ",
    "go_memstats_heap_alloc_bytes ",
    "go_memstats_heap_inuse_bytes ",
    "go_memstats_heap_released_bytes ",
    "go_memstats_next_gc_bytes ",
    "go_memstats_sys_bytes ",
    "process_resident_memory_bytes ",
)
PATHS = [path(model.name(i)) for i in range(COUNT)]


def metrics():
    response = requests.get("http://datalink:9090/metrics", timeout=5)
    response.raise_for_status()
    fields = {}
    for line in response.text.splitlines():
        if line.startswith(FIELDS) and "{" not in line:
            key, value = line.split()
            fields[key.removeprefix("datalink_")] = float(value)
    emit("metrics", at=now(), **fields)
    return fields


def payload(seq, at):
    return message(seq, at, 256, PAD)


class Trial:
    def __init__(self, seconds, outage=None):
        self.outage = outage
        self.sent = array("q", [0]) * (COUNT * seconds)
        self.confirmed = bytearray(len(self.sent))
        self.ack = {} if seconds == 30 else None
        self.failed = self.repeated = self.late = self.tail = self.foreign = 0
        self.unsent = self.gaps = self.slow = self.lag = self.maxlag = 0
        self.last = 0
        self.start = now() + NS // 5
        self.end = self.start + seconds * NS

    def record(self, w):
        seq = int(w["Value"].split("|")[0])
        if not (
            0 <= seq < len(self.sent)
            and self.sent[seq]
            and w["Path"] == PATHS[seq % COUNT]
            and w["Value"] == json.loads(payload(seq, self.sent[seq]))["value"]
        ):
            if self.outage:
                self.outage.record(w)
            else:
                self.foreign += 1
        elif not 200 <= w["Status"] < 300:
            self.failed += 1
        elif self.confirmed[seq]:
            self.repeated += 1
        else:
            self.confirmed[seq] = 1
            if self.ack is not None:
                self.ack[seq] = w["At"]
            if w["At"] > self.end + NS:
                self.tail += 1
            elif w["At"] > self.end:
                self.late += 1

    def at_restore(self, restored):
        during = [i for i, at in enumerate(self.sent) if 0 < at < restored]
        return {
            "restored": restored,
            "sent_before_restore": len(during),
            "missing_at_restore": sum(
                i not in self.ack or self.ack[i] >= restored for i in during
            ),
            "still_missing": sum(i not in self.ack for i in during),
        }

    def observe(self):
        for w in collect():
            self.record(w)
        return metrics()

    def sample(self, stop):
        while not stop.wait(1):
            self.observe()

    def receipts(self, pub, batch):
        for topic, data, at, info in batch:
            arrival = pub.seen.pop((topic, data), None)
            self.unsent += not info.is_published()
            if arrival is None:
                self.gaps += 1
            else:
                self.slow += arrival - at > NS // 50
                self.last = max(self.last, arrival)

    def send(self, pub, sampler):
        batch, previous = [], []
        for seq in range(len(self.sent)):
            deadline = self.start + seq * NS // COUNT
            pause(deadline)
            at = self.sent[seq] = now()
            self.lag += at - deadline > NS // 50
            self.maxlag = max(self.maxlag, at - deadline)
            topic, data = model.topic(seq % COUNT), payload(seq, at)
            try:
                info = pub.send(topic, data)
            except RuntimeError as err:
                emit("input_error", sent=seq, scheduled=len(self.sent), error=str(err))
                raise
            batch.append((topic, data, at, info))
            if len(batch) == COUNT:
                if sampler.done():
                    sampler.result()
                self.receipts(pub, previous)
                previous, batch = batch, []
        pause(self.end + NS)
        self.receipts(pub, previous)

    def report(self, pub):
        n = len(self.sent)
        valid = not (
            self.unsent
            or self.gaps
            or pub.lost.is_set()
            or self.maxlag > NS // 20
            or self.lag > n // 100
            or self.last > self.end + NS // 20
            or self.slow > n // 100
        )
        emit(
            "trial",
            start=self.start,
            end=self.end,
            valid=valid,
            scheduled=n,
            gaps=self.gaps,
            unsent=self.unsent,
            disconnected=pub.lost.is_set(),
            lag_max_ns=self.maxlag,
            lag_over_20ms=self.lag,
            reference_over_20ms=self.slow,
            last_reference=self.last,
            success=sum(self.confirmed) - self.tail,
            late=self.late,
            after_grace=self.tail,
            repeated=self.repeated,
            failed=self.failed,
            foreign=self.foreign,
            missing=self.confirmed.count(0),
        )

    def verify(self, deadline):
        expected = {
            model.name(i): json.loads(payload(seq, self.sent[seq]))["value"]
            for i, seq in enumerate(range(len(self.sent) - COUNT, len(self.sent)))
        }
        while True:
            response = requests.get(
                base + model.target.split("/submodel-elements/")[0], timeout=10
            )
            response.raise_for_status()
            actual = {
                p["idShort"]: p.get("value")
                for p in response.json()["submodelElements"]
            }
            correct = sum(actual.get(k) == v for k, v in expected.items())
            if correct == COUNT or now() >= deadline:
                return correct
            self.observe()
            time.sleep(0.5)


def exercise(pub, seconds, outage=None):
    stop = Event()
    trial = Trial(seconds, outage)
    with ThreadPoolExecutor(1) as pool:
        sampler = pool.submit(trial.sample, stop)
        try:
            trial.send(pub, sampler)
        finally:
            stop.set()
            sampler.result()
    return trial


def resumed():
    input()
    return now()


def main(case):
    load = Load("datalink", COUNT)
    if not load.warm():
        raise RuntimeError("canary failed")
    pub = load.pub
    restored = outage = None
    if case in ("mosquitto", "repository"):
        emit("interrupt")
        input()  # service stopped
        with ThreadPoolExecutor(1) as pool:
            restart = pool.submit(resumed)
            if case == "repository":
                outage = exercise(pub, 30)
                outage.observe()
                outage.report(pub)
            else:
                # Do not let the driver queue QoS 1 messages for replay.
                start = now()
                offline = 0
                for seq in range(30 * COUNT):
                    pause(start + seq * NS // COUNT)
                    if not pub.client.is_connected():
                        offline += 1
                    if seq % COUNT == 0:
                        metrics()
                emit("offline", scheduled=30 * COUNT, unavailable=offline)
                pub.close()
            restored = restart.result()
        if case == "mosquitto":
            for attempt in range(20):
                try:
                    pub = Publisher()
                    break
                except OSError:
                    if attempt == 19:
                        raise
                    time.sleep(0.5)
        else:
            model.repo.wait(30)
        # Allow MQTT resubscription and retry of retained writes.
        while now() - restored < 30 * NS:
            state = metrics()
            if now() - restored >= 5 * NS and not (
                state["writes_pending"] or state["queue_pending"]
            ):
                break
            time.sleep(1)
        if case == "repository":
            outage.observe()

    metrics()
    trial = exercise(pub, 3600 if case == "hour" else 3 if restored else 10, outage)
    deadline = (restored or trial.end) + 60 * NS
    while True:
        state = trial.observe()
        if now() >= deadline or not (state["writes_pending"] or state["queue_pending"]):
            break
        time.sleep(1)
    correct = trial.verify(deadline)
    elapsed = now() - restored if restored else None
    trial.observe()
    if outage:
        emit(
            "outage",
            **outage.at_restore(restored),
            after_grace=outage.tail,
            failed=outage.failed,
            repeated=outage.repeated,
            foreign=outage.foreign,
        )
    trial.report(pub)
    pub.close()
    emit("final", correct=correct, recovery_ns=elapsed)


if __name__ == "__main__":
    main(sys.argv[1])
