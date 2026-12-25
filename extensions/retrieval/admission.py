"""Per-process bounded admission for WeKnora retrieval. No storage of inputs."""

import asyncio, random, os, time
from contextlib import asynccontextmanager
from collections import Counter
from aiohttp import ClientTimeout, ClientError


def retry_delay(code, headers, payload, attempt):
    # Only explicit rejections before execution. Never retry quota exhaustion,
    # malformed errors, successful fragments, upstream I/O errors or timeouts.
    if code != 429 or attempt >= 2 or not isinstance(payload, dict):
        return None
    e = payload.get("error")
    if (
        not isinstance(e, dict)
        or e.get("type") != "gateway_error"
        or e.get("code") != 429
    ):
        return None
    if (e.get("message"), e.get("reason")) not in (
        ("Key limit reached", "concurrent_limit"),
        ("Key limit reached", "model_concurrent_limit"),
        ("Inference queue full", "model_busy"),
    ):
        return None
    hint = headers.get("Retry-After", "")
    if (
        not hint.isascii()
        or not hint.isdigit()
        or len(hint) > 2
        or not 1 <= int(hint) <= 8
    ):
        return None
    return max(int(hint), 2**attempt) + random.uniform(0.1, 0.45)


def room(data, model):
    # ACL, RPM, daily limits and all final decisions stay at the gateway.
    for block, maximum in ((data["total"], 64), (data["models"][model], 32)):
        c = block["concurrent"]
        n = c["running"]
        limit = c["limit"]
        if type(n) != int or n < 0 or n > maximum:
            raise ValueError()
        if limit is None and block is not data["total"]:
            continue
        if type(limit) != int or not 1 <= limit <= maximum:
            raise ValueError()
        if n >= limit:
            return False
    return True


async def read_quota(cl, url, headers, tls, model, observer):
    async with cl.get(
        url + "gateway/quota",
        ssl=tls,
        headers=headers,
        allow_redirects=False,
        timeout=ClientTimeout(total=0.65),
    ) as r:
        if r.status != 200:
            raise ValueError()
        data = await r.json(content_type=None)
        can_send = room(data, model)
        total = data["total"]["concurrent"]
        observer(total["limit"], total["running"])
        return can_send


class Admission:
    def __init__(self, signal="/run/wk-demand", max_wait=24, slots=2):
        self.slots = slots
        self.signal = signal
        self.stats = Counter()
        self.waiters = []
        self.running = set()
        self.burst = 0
        self.changed = asyncio.Event()
        self.pulse = None
        self.max_wait = max_wait
        self.next_probe = 0
        self.probing = False
        self.errors_until = 0
        self.pressure = False

    def observe(self, limit, running):
        # Includes direct Qwen4, OCR and image traffic not seen by wk-text.
        self.stats["quota_limit"] = limit
        self.stats["peak_seen"] = max(running, self.stats["peak_seen"])
        self.pressure = running >= limit - 1
        if self.pressure:
            self.stats["near_limit"] += 1
        self.mark()

    def mark(self):
        active = bool(self.waiters or self.running)
        if not active:
            self.pressure = False
        if self.signal:
            try:
                if active and self.pressure:
                    os.utime(self.signal, None)
                else:
                    os.utime(self.signal, (0, 0))
            except OSError:
                self.stats["signal_error"] += 1
        if active and not self.pulse:
            self.pulse = asyncio.get_running_loop().call_later(0.35, self.refresh)
        elif not active and self.pulse:
            self.pulse.cancel()
            self.pulse = None

    def refresh(self):
        self.pulse = None
        self.mark()

    def notify(self):
        self.changed.set()
        self.changed = asyncio.Event()
        self.mark()

    def head(self):
        if self.probing or len(self.running) >= self.slots:
            return
        eligible = [v for v in self.waiters if v[0] not in self.running]
        if not eligible:
            return
        # Give queries and reranking a short path; after three, prefer a document.
        return next((v for v in eligible if v[1] == (self.burst < 3)), eligible[0])

    @asynccontextmanager
    async def slot(self, kind, urgent, probe, meta, deadline):
        ticket = (kind, urgent, object())
        self.waiters.append(ticket)
        self.stats["peak_wait"] = max(self.stats["peak_wait"], len(self.waiters))
        self.notify()
        start = time.monotonic()
        granted = False
        try:
            while True:
                now = time.monotonic()
                left = deadline - now
                if left <= 0:
                    self.stats["expired"] += 1
                    raise Busy()
                event = self.changed
                delay = left
                if self.head() is ticket:
                    if self.next_probe > now:
                        delay = min(delay, self.next_probe - now)
                    else:
                        self.probing = True
                        try:
                            ok = True
                            if now >= self.errors_until:
                                try:
                                    self.stats["probes"] += 1
                                    ok = await probe()
                                except (
                                    ClientError,
                                    asyncio.TimeoutError,
                                    OSError,
                                    ValueError,
                                    KeyError,
                                    TypeError,
                                ):
                                    # Quota telemetry is advisory. Fall back to normal protected POST.
                                    self.pressure = False
                                    self.errors_until = time.monotonic() + 2
                                    self.stats["probe_error"] += 1
                            if time.monotonic() >= deadline:
                                self.stats["expired"] += 1
                                raise Busy()
                            if not ok:
                                self.stats["full"] += 1
                                meta["full"] = meta.get("full", 0) + 1
                                self.next_probe = time.monotonic() + random.uniform(
                                    0.17, 0.28
                                )
                                continue
                            self.burst = self.burst + 1 if urgent else 0
                            self.waiters.remove(ticket)
                            self.running.add(kind)
                            self.next_probe = time.monotonic() + 0.018
                            granted = True
                            break
                        finally:
                            self.probing = False
                            self.notify()
                try:
                    await asyncio.wait_for(event.wait(), delay)
                except asyncio.TimeoutError:
                    pass
            meta["queue_ms"] += round(1000 * (time.monotonic() - start))
            self.stats["grants"] += 1
            yield
        finally:
            if granted:
                self.running.remove(kind)
            else:
                self.waiters.remove(ticket)
            self.notify()


class Busy(Exception):
    pass
