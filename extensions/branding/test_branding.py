from base64 import b64encode
from io import BytesIO
from unittest import TestCase, main

from fastapi import HTTPException
from PIL import Image, PngImagePlugin

import app


def sample(size=(24, 24), color="navy"):
    meta = PngImagePlugin.PngInfo()
    meta.add_text("note", "dummy-tag")
    out = BytesIO()
    Image.new("RGBA", size, color).save(out, format="PNG", pnginfo=meta)
    return "data:image/png;base64," + b64encode(out.getvalue()).decode()


class BrandTests(TestCase):
    def test_strips_metadata(self):
        cleaned = app.png(sample(), "logo")
        self.assertNotIn(b"dummy-tag", cleaned)
        self.assertEqual(Image.open(BytesIO(cleaned)).size, (24, 24))

    def test_bad_icons(self):
        for value in [sample((30, 20)), sample(color=(0, 0, 0, 0)), "not an image"]:
            with self.assertRaises(HTTPException) as caught:
                app.png(value, "favicon")
            self.assertEqual(caught.exception.status_code, 400)

    def test_requires_authentication(self):
        with self.assertRaises(HTTPException) as caught:
            app.admin("")
        self.assertEqual(caught.exception.status_code, 401)


if __name__ == "__main__":
    main()
