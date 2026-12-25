import unittest, runpy, os, ssl, sys
from pathlib import Path
from unittest.mock import patch
import github_reader, github_route


class Services(unittest.TestCase):
    def test_reader(self):
        self.assertEqual(
            github_reader.endpoint("https://github.com/org/repo/blob/main/file"),
            "/repos/org/repo/contents/file?ref=main",
        )
        for url in (
            "http://github.com/org/repo",
            "https://github.com/org/repo?secret=abc",
            "https://user@github.com/a/b",
            "https://github.com/a/b/blob/main/..",
        ):
            with self.assertRaises(github_reader.Denied):
                github_reader.endpoint(url)
        for ip in ("127.0.0.1", "invalid", "::1"):
            self.assertFalse(github_route.valid(ip))

    def test_alignment(self):
        def key(p):
            return "sk-" + "a" * 40 if p.name == "gateway" else "b" * 64

        with (
            patch.dict(os.environ, WK_GATEWAY_URL="https://gateway.invalid"),
            patch.dict(sys.modules, context=object()),
            patch.object(Path, "read_text", key),
            patch.object(ssl, "create_default_context"),
        ):
            bridge = runpy.run_path(str(Path(__file__).with_name("bridge.py")))
        data = dict(
            text="你好。再见！",
            words=[
                dict(word="你好", start=0, end=1),
                dict(word="再见", start=1, end=2),
            ],
            duration=2,
        )
        self.assertEqual(
            [s["text"] for s in bridge["timed"](data)["segments"]], ["你好。", "再见！"]
        )
        data["words"][1]["end"] = 3
        with self.assertRaises(ValueError):
            bridge["timed"](data)
