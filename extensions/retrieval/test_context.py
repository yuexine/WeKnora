import gzip, hashlib, os, tempfile, unittest, runpy
from pathlib import Path
from unittest.mock import patch
from tokenizers import Tokenizer, models, pre_tokenizers


class Window(unittest.TestCase):
    def test_split_merge(self):
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / "fixture.gz"
            t = Tokenizer(models.WordLevel({"[UNK]": 0, "a": 1}, unk_token="[UNK]"))
            t.pre_tokenizer = pre_tokenizers.Whitespace()
            p.write_bytes(gzip.compress(t.to_str().encode()))
            with patch.dict(
                os.environ,
                WK_TOKENIZER=str(p),
                WK_TOKENIZER_SHA256=hashlib.sha256(p.read_bytes()).hexdigest(),
                WK_EMBED_DIM="2",
                WK_EMBED_CAP="64",
            ):
                w = runpy.run_path(str(Path(__file__).with_name("context.py")))
            size, layout = w["plan"](["a " * 90, "b"], "document")
            self.assertEqual(size, 2)
            self.assertGreater(len(layout), 2)
            data = [
                dict(index=i, embedding=[1, 0] if row == 0 else [0, 1])
                for i, (row, _, _) in enumerate(layout)
            ]
            groups = w["merge"](size, layout, [(len(data), dict(data=data[::-1]))])[
                "data"
            ]
            self.assertEqual([x["embedding"] for x in groups], [[1, 0], [0, 1]])
            with self.assertRaises(RuntimeError):
                w["merge"](size, layout, [(len(data), dict(data=data[:-1]))])
