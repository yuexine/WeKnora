"""Use synthetic data and a private temporary output directory."""

import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile

from openpyxl import load_workbook
from pypdf import PdfReader
import wkoffice


class OfficeTest(unittest.TestCase):
    def test_exports(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.dict(os.environ, {"WKOFFICE_OUTPUT": tmp}),
        ):
            formats = ["docx", "xlsx", "pptx"]
            if Path(wkoffice.FONT).is_file():
                formats.append("pdf")
            paths = wkoffice.deliver(
                "绘画用品",
                formats,
                sections=[("统计", "按品种核算。")],
                columns=["名称", "件数"],
                rows=[["画纸", 2], ["彩笔", 3]],
                sum_columns=["件数"],
                chart=("名称", "件数"),
            )
            self.assertEqual(set(formats), {Path(p).suffix[1:] for p in paths})
            for file in map(Path, paths):
                self.assertEqual(file.parent, Path(tmp))
                if file.suffix == ".pdf":
                    self.assertGreater(len(PdfReader(file).pages), 0)
                    continue
                with ZipFile(file) as zd:
                    self.assertIsNone(zd.testzip())
                if file.suffix == ".xlsx":
                    book = load_workbook(file, data_only=False)
                    self.assertTrue(
                        any(
                            str(cell.value).startswith("=SUM(")
                            for sheet in book
                            for row in sheet
                            for cell in row
                        )
                    )
                    book.close()

    def test_inconsistent_sum(self):
        with self.assertRaises(ValueError):
            wkoffice.deliver(
                "Totals",
                "xlsx",
                columns=["Item", "Qty"],
                rows=[["A", 1], ["Total", 3]],
                sum_columns=["Qty"],
            )


if __name__ == "__main__":
    unittest.main()
