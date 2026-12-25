"""Internal PDF adapter for the existing wk-paddle bridge. No keys or outbound network."""

import contextlib
import os
import http.client
import json
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


MIB = 1 << 20


def limit(key, default, maxval=65536):
    n = int(os.getenv(key, str(default)))
    if not 1 <= n <= maxval:
        raise ValueError(key)
    return n


BRIDGE = os.getenv("WK_OCR_HOST", "wk-paddle:8881")
RESULT = limit("WK_RESULT_MB", 128) * MIB
MAX_PDF = limit("MAX_FILE_SIZE_MB", 50) * MIB
MAX_REQUEST = 4 * ((MAX_PDF + 2) // 3) + MIB
WIRE = limit("WK_OCR_WIRE_MB", 64) * MIB
LAYOUT = "/layout-parsing"
duration = os.getenv("WEKNORA_PADDLEOCR_VL_TIMEOUT", "1000s")
if not re.fullmatch(r"(?:[0-9]+[hms])+", duration):
    raise ValueError("invalid OCR duration")
BUDGET = sum(
    int(n) * {"h": 3600, "m": 60, "s": 1}[unit]
    for n, unit in re.findall(r"([0-9]+)([hms])", duration)
)
if not 60 <= BUDGET <= 86400:
    raise ValueError("invalid OCR duration")
# Only one large envelope in memory. Existing small requests use independent slots.
large = threading.BoundedSemaphore(limit("WK_OCR_LARGE_SLOTS", 1, 16))
small = threading.BoundedSemaphore(limit("WK_OCR_SMALL_SLOTS", 3, 64))


def unique(pairs):
    obj = {}
    for key, value in pairs:
        if key in obj or (key.casefold() == "file" and key != "file"):
            raise ValueError("duplicate or ambiguous key")
        obj[key] = value
    return obj


def decode(body):
    # WeKnora sends canonical JSON and an unescaped standard-base64 file.
    # Read metadata separately to avoid several 800 MiB Unicode copies.
    m = re.compile(rb'"file"\s*:\s*"').search(body, 0, MIB)
    if not m:
        raise ValueError("missing file")
    start = m.end()
    end = body.find(b'"', start)
    if end <= start or len(body) - (end - start) > MIB or (end - start) % 4:
        raise ValueError("invalid file length")
    opts = json.loads(body[:start] + body[end:], object_pairs_hook=unique)
    if (
        not isinstance(opts, dict)
        or opts.pop("file", None) != ""
        or type(opts.get("fileType")) is not int
    ):
        raise ValueError("invalid options")
    import binascii, sys

    if sys.version_info >= (3, 11):
        raw = binascii.a2b_base64(memoryview(body)[start:end], strict_mode=True)
    else:
        import base64

        raw = base64.b64decode(body[start:end], validate=True)
    if len(raw) > MAX_PDF:
        raise OverflowError()
    if not (
        (opts["fileType"] == 0 and raw.startswith(b"%PDF-"))
        or (
            opts["fileType"] == 1
            and raw.startswith((b"\xff\xd8\xff", b"\x89PNG\r\n\x1a\n"))
        )
    ):
        raise ValueError("unsupported async file")
    return raw


def async_result(handler, raw, deadline):
    with contextlib.closing(http.client.HTTPConnection(BRIDGE, timeout=120)) as conn:
        conn.request(
            "POST",
            "/internal/async-document",
            raw,
            {"Content-Type": "application/octet-stream"},
        )
        conn.sock.settimeout(max(1, deadline - time.monotonic()))
        r = conn.getresponse()
        if r.status != 200:
            print("async document failed status=%d" % r.status)
            return handler.send_error(
                r.status if r.status in (400, 413, 415, 429, 503) else 502
            )
        length = int(r.getheader("Content-Length", "0"))
        if not 0 < length <= RESULT:
            raise ValueError("bad result length")
        handler.send_response(200)
        handler.send_header("Content-Type", "application/json")
        handler.send_header("Content-Length", str(length))
        handler.end_headers()
        remain = length
        while remain:
            block = r.read(min(remain, MIB))
            if not block:
                handler.close_connection = True
                return
            handler.wfile.write(block)
            remain -= len(block)
        print("async document bytes=%d result_bytes=%d" % (len(raw), length))


def upstream(path, payload, deadline):
    timeout = min(875 if payload else 5, deadline - time.monotonic())
    if timeout <= 0:
        raise TimeoutError
    with contextlib.closing(
        http.client.HTTPConnection(BRIDGE, timeout=timeout)
    ) as conn:
        if payload is None:
            conn.request("GET", path)
        else:
            if len(payload) > WIRE:
                raise ValueError("part exceeds bridge limit")
            conn.request("POST", LAYOUT, payload, {"Content-Type": "application/json"})
        r = conn.getresponse()
        if r.status != 200:
            raise RuntimeError("upstream status %d" % r.status)
        body = r.read(RESULT + 1)
        if len(body) > RESULT:
            raise RuntimeError("oversized response")
        return body


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, data):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path not in ("/health", LAYOUT):
            return self.send_error(404)
        try:
            self.reply(upstream(self.path, None, time.monotonic() + 6))
        except Exception:
            self.send_error(502)

    def do_POST(self):
        if self.path != LAYOUT:
            return self.send_error(404)
        if self.headers.get_content_type() != "application/json":
            return self.send_error(415)
        sizes = self.headers.get_all("Content-Length") or []
        if (
            len(sizes) != 1
            or not re.fullmatch(r"[0-9]{1,10}", sizes[0])
            or "Transfer-Encoding" in self.headers
        ):
            return self.send_error(411)
        size = int(sizes[0])
        if size > MAX_REQUEST:
            return self.send_error(413)
        deadline = time.monotonic() + BUDGET
        gate = large if size > WIRE else small
        if not gate.acquire(timeout=300):
            return self.send_error(503)
        try:
            self.connection.settimeout(120)
            body = self.rfile.read(size)
            if len(body) != size:
                return self.send_error(400)
            if size <= WIRE:
                data = upstream(LAYOUT, body, deadline)
            else:
                raw = decode(body)
                del body
                return async_result(self, raw, deadline)
            self.reply(data)
        except OverflowError:
            self.send_error(413)
        except ValueError:
            self.send_error(400)
        except (BrokenPipeError, ConnectionResetError):
            pass
        except Exception as exc:
            print("pdf request failed", type(exc).__name__)
            self.send_error(502, "Document recognition failed")
        finally:
            gate.release()


class Server(ThreadingHTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        conn.settimeout(20)
        return conn, addr


if __name__ == "__main__":
    Server(("0.0.0.0", 8881), Handler).serve_forever()
