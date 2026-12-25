import unittest, tempfile
from pathlib import Path
from unittest.mock import patch
import idle, snapshot


class Maintenance(unittest.TestCase):
    def test_inventory(self):
        with tempfile.TemporaryDirectory() as tmp:
            p = Path(tmp) / "file"
            p.write_bytes(b"before")
            old = snapshot.inventory(tmp)
            p.write_bytes(b"after")
            self.assertNotEqual(old, snapshot.inventory(tmp))
            (Path(tmp) / "link").symlink_to(p)
            with self.assertRaises(ValueError):
                snapshot.inventory(tmp)

    def test_dangling_graph(self):
        with self.assertRaises(ValueError):
            snapshot.validate([{"data": [{"row": [1]}]}, {"data": [{"row": [1, 2]}]}])

    def test_idle_requires_repeated_observation(self):
        with tempfile.TemporaryDirectory() as tmp:
            cid = "a" * 64
            events = []

            def engine(*args, **kwargs):
                if args[0] == "kill":
                    events.append(args)
                return cid

            with patch.multiple(
                idle,
                create=True,
                ops=Path(tmp),
                b=engine,
                meta=lambda _: ("session",),
                dbsafe=lambda _: True,
                lease=lambda *a: True,
            ):
                idle.sweep(True)
                self.assertFalse(events)
                with patch("time.time", return_value=idle.time.time() + 90):
                    idle.sweep(True)
            self.assertEqual(events, [("kill", "--signal=TERM", cid)])
