import base64, unittest
import batches
from unittest.mock import patch


class TestEnvelope(unittest.TestCase):
    def test_pdf(self):
        doc = b"%PDF-1.7"
        data = b'{"file":"' + base64.b64encode(doc) + b'","fileType":0}'
        self.assertEqual(batches.decode(data), doc)
        with patch.object(batches, "MAX_PDF", len(doc) - 1):
            with self.assertRaises(OverflowError):
                batches.decode(data)
        for bad in [
            data.replace(b'"file":', b'"file":"","file":'),
            data.replace(b":0", b":1"),
            data.replace(b'"file":', b'"File":'),
        ]:
            with self.assertRaises(ValueError):
                batches.decode(bad)
