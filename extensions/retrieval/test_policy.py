import unittest, asyncio, time, os, tempfile, random
from admission import *


class Cases(unittest.IsolatedAsyncioTestCase):
    def test_quota(self):
        def check(limit, n, model, m=0):
            return room(
                {
                    "total": {"concurrent": dict(limit=limit, running=n)},
                    "models": {"x": {"concurrent": dict(limit=model, running=m)}},
                },
                "x",
            )

        self.assertTrue(check(16, 13, None))
        self.assertTrue(check(64, 63, 32))
        self.assertFalse(check(16, 16, None))
        self.assertFalse(check(16, 8, 1, 1))
        for vals in [(65, 0, None), (16, 2, 33), (16, True, None), (8, 65, 1)]:
            with self.assertRaises(ValueError):
                check(*vals)

    async def test_last_permit(self):
        with tempfile.NamedTemporaryFile() as f:
            a = Admission(f.name)
            for cap, n, busy in [
                (16, 7, False),
                (16, 14, False),
                (16, 15, True),
                (8, 7, True),
                (32, 31, True),
            ]:

                async def probe():
                    a.observe(cap, n)
                    return True

                async with a.slot(
                    "rank", True, probe, dict(queue_ms=0), time.monotonic() + 2
                ):
                    self.assertEqual(os.stat(f.name).st_mtime > 0, busy)
                self.assertEqual(os.stat(f.name).st_mtime, 0)

            async def full():
                a.observe(16, 16)
                return False

            with self.assertRaises(Busy):
                async with a.slot(
                    "embed", False, full, dict(queue_ms=0), time.monotonic() + 0.08
                ):
                    self.fail()
            self.assertFalse(a.pressure or a.running or a.waiters)
            self.assertEqual(os.stat(f.name).st_mtime, 0)

    def test_retry(self):
        for why in [
            "model_busy",
            "concurrent_limit",
            "model_concurrent_limit",
            "daily_limit",
            "rpm_limit",
            "unknown",
            None,
        ]:
            e = {
                "error": {
                    "message": "Inference queue full"
                    if why == "model_busy"
                    else "Key limit reached",
                    "type": "gateway_error",
                    "reason": why,
                    "code": 429,
                }
            }
            for hint in ["3", "99", "0", "", "4s", "0.1"]:
                for k in range(4):
                    d = retry_delay(429, {"Retry-After": hint}, e, k)
                    if (
                        hint == "3"
                        and k < 2
                        and why
                        in ("model_busy", "concurrent_limit", "model_concurrent_limit")
                    ):
                        self.assertTrue(3 < d < 3.46)
                    else:
                        self.assertIsNone(d)
        for status in (400, 401, 404, 500, 502, 504):
            self.assertIsNone(retry_delay(status, {}, None, 0))

    async def test_load(self):
        with tempfile.NamedTemporaryFile() as f:
            a = Admission(f.name)
            active = set()
            seen = []

            async def probe():
                return True

            async def job(i):
                k = i % 2
                async with a.slot(
                    k, i % 5 != 0, probe, dict(queue_ms=0), time.monotonic() + 5
                ):
                    self.assertNotIn(k, active)
                    active.add(k)
                    seen.append(i)
                    await asyncio.sleep(0.029)
                    active.remove(k)

            await asyncio.gather(*(job(i) for i in range(10)))
            self.assertEqual(len(seen), 10)
            self.assertLessEqual(seen.index(0), 4)
            self.assertFalse(a.running or a.waiters or a.pulse)
            self.assertEqual(os.stat(f.name).st_mtime, 0)

    async def test_saturation(self):
        a = Admission(None)

        async def probe():
            return a.stats["probes"] >= 3

        async def job(i):
            async with a.slot(1, i == 1, probe, dict(queue_ms=0), time.monotonic() + 3):
                return i

        x = asyncio.create_task(job(0))
        await asyncio.sleep(0.03)
        y = asyncio.create_task(job(1))
        await asyncio.sleep(0.03)
        self.assertFalse(a.running)
        z = asyncio.create_task(job(2))
        x.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await x
        self.assertEqual(await asyncio.gather(y, z), [1, 2])
        self.assertFalse(a.waiters or a.running)
        self.assertEqual(a.stats["full"], 2)

    async def test_failure(self):
        a = Admission(None)

        async def fail():
            raise TimeoutError()

        async with a.slot(1, False, fail, dict(queue_ms=0), time.monotonic() + 2):
            pass
        self.assertEqual(a.stats["probe_error"], 1)
        self.assertEqual(a.stats["grants"], 1)
        a.errors_until = 0

        async def full():
            return False

        with self.assertRaises(Busy):
            async with a.slot(
                1, False, full, dict(queue_ms=0), time.monotonic() + 0.08
            ):
                self.fail()
        self.assertFalse(a.running or a.waiters)

    async def test_one_probe(self):
        a = Admission(None)

        async def stuck():
            await asyncio.sleep(3)

        async def work():
            async with a.slot(1, False, stuck, dict(queue_ms=0), time.monotonic() + 5):
                pass

        tasks = [asyncio.create_task(work()) for _ in range(10)]
        await asyncio.sleep(0.06)
        self.assertEqual(a.stats["probes"], 1)
        for t in tasks:
            t.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        self.assertFalse(a.waiters or a.running or a.probing)


if __name__ == "__main__":
    unittest.main(verbosity=2)
