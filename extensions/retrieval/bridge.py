"""Narrow WeKnora connector to the unified model gateway. No text or credentials in logs."""

import asyncio, hmac, json, random, re, ssl, time, unicodedata
from pathlib import Path
import os
from urllib.parse import urlsplit
from aiohttp import ClientSession, ClientTimeout, FormData, web
import admission as policy
import context as window


def limit(name, default, high=256):
    n = int(os.getenv(name, str(default)))
    if not 1 <= n <= high:
        raise ValueError(name)
    return n


asr_timeout = limit("WK_ASR_SECONDS", 1190, 86400)
retrieval_timeout = limit("WK_RETRIEVAL_SECONDS", 135, 86400)
slots = limit("WK_RETRIEVAL_SLOTS", 2)
admission = policy.Admission(
    os.getenv("WK_DEMAND_FILE", "/run/wk-demand"),
    limit("WK_RETRIEVAL_WAIT_SECONDS", 24),
    slots,
)
planning = asyncio.Semaphore(1)
origin = urlsplit(os.environ["WK_GATEWAY_URL"])
if (
    origin.scheme != "https"
    or not origin.hostname
    or origin.username is not None
    or origin.query
    or origin.fragment
    or origin.path not in ("", "/")
):
    raise ValueError("invalid gateway")
URL = "https://" + origin.netloc + "/v1/"
EMB = os.getenv("WK_EMBED_MODEL", "embedding")
RANK = os.getenv("WK_RANK_MODEL", "rerank")
NEMO = os.getenv("WK_ALT_EMBED_MODEL", "embedding-alt")
ASR = os.getenv("WK_ASR_MODEL", "asr")
ALIGN = os.getenv("WK_ALIGN_MODEL", "asr-aligned")
if len(set([EMB, RANK, NEMO, ASR, ALIGN])) != 5:
    raise ValueError("duplicate model")
routes = {
    EMB: "embeddings",
    NEMO: "embeddings",
    RANK: "rerank",
    ASR: "audio/transcriptions",
    ALIGN: "audio/transcriptions",
}


def clean(text):
    return "".join(
        c for c in unicodedata.normalize("NFKC", text).casefold() if c.isalnum()
    )


def timed(data):
    # Map word alignments into WeKnora's sentence time ranges. Preserve punctuation.
    words = data["words"]
    text = data["text"]
    if not text.strip():
        return dict(text="", duration=data["duration"], segments=[])
    if not words:
        raise ValueError
    dur = float(data["duration"])
    prev = 0
    for w in words:
        if not (prev <= w["start"] <= w["end"] <= dur + 0.001):
            raise ValueError
        prev = w["start"]

    def segment(i, j, t):
        return dict(start=words[i]["start"], end=words[j]["end"], text=t.strip())

    parts = re.split(r"(?<=[。！？；!?;])|(?<=\.)\s+|\n+", text)
    a = b = 0
    seg = []
    for p in parts:
        if not p.strip():
            continue
        token = clean(p)
        found = ""
        while b < len(words) and len(found) < len(token):
            found += clean(words[b]["word"])
            b += 1
        if not token or found != token:
            break
        seg.append(segment(a, b - 1, p))
        a = b
    if (
        a != len(words)
        or not seg
        or clean("".join(z["text"] for z in seg)) != clean(text)
    ):
        seg = [segment(0, len(words) - 1, text)]
    return dict(text=text, segments=seg, duration=dur)


def readkey(name):
    k = Path("/auth", name).read_text().strip()
    pattern = r"sk-[A-Za-z0-9._-]{32,128}" if name == "gateway" else r"[a-f0-9]{64}"
    if not re.fullmatch(pattern, k):
        raise RuntimeError("missing connector credential")
    return "Bearer " + k


up = readkey("gateway")
local = readkey("connector").encode()
tls = ssl.create_default_context(cafile="/auth/ca.crt")
tls.minimum_version = ssl.TLSVersion.TLSv1_2
audio_lock = asyncio.Semaphore(1)
pending = asyncio.Semaphore(limit("WK_PENDING", 10))
# Bound new traffic under the same application credential. Keep the two ASR
# configurations on the same semaphore. Do not bypass gateway admission.
shared = asyncio.Semaphore(slots)


def audio_delay(code, headers, payload, attempt):
    if code != 429 or attempt >= 3 or not isinstance(payload, dict):
        return None
    e = payload.get("error")
    if (
        not isinstance(e, dict)
        or e.get("type") != "gateway_error"
        or e.get("message") not in ("Key limit reached", "Inference queue full")
    ):
        return None
    hint = headers.get("Retry-After", "")
    if not hint.isdigit() or len(hint) > 2 or not 0 < int(hint) <= 8:
        return None
    return max(int(hint), 2**attempt) + random.uniform(0.1, 0.5)


def error(code):
    return web.json_response(
        {"error": {"message": "Retrieval connector request failed", "code": code}},
        status=code,
    )


async def handler(req):
    if not hmac.compare_digest(req.headers.get("Authorization", "").encode(), local):
        return error(401)
    if pending.locked():
        admission.stats["overload"] += 1
        return error(429)
    async with pending:
        try:
            return await serve(req)
        except (KeyError, ValueError, TypeError, AttributeError):
            return error(400)
        except policy.Busy:
            res = error(429)
            res.headers["Retry-After"] = "3"
            return res
        except asyncio.TimeoutError:
            admission.stats["timeout"] += 1
            return error(504)
        except web.HTTPException:
            raise
        except Exception as ex:
            admission.stats["errors"] += 1
            print("failed", type(ex).__name__, flush=True)
            return error(502)


async def serve(req):
    path = req.path.removeprefix("/v1/")
    meta = {}
    if path == "audio/transcriptions":
        fields = await req.post()
        model = fields["model"]
        if routes.get(model) != path or not isinstance(fields["file"], web.FileField):
            return error(400)
        kind = ASR
        # A fresh multipart form per unadmitted attempt. The source file
        # is owned by aiohttp and would otherwise be closed on first send.
        clip = None

        def args():
            nonlocal clip
            if clip is None:
                clip = fields["file"].file.read()
            form = FormData()
            form.add_field("model", ASR)
            form.add_field(
                "response_format", "verbose_json" if model == ALIGN else "json"
            )
            if "language" in fields:
                form.add_field("language", fields["language"])
            form.add_field(
                "file", clip, filename="clip", content_type="application/octet-stream"
            )
            return {"data": form}
    else:
        if req.content_length and req.content_length > 4 * 1024**2:
            return error(413)
        q = await req.json()
        model = q["model"]
        if routes.get(model) != path:
            return error(400)
        kind = model
        if path == "embeddings":
            role = q.get("input_type", "document")
            if (
                role not in ("query", "document", "passage")
                or q.get("dimensions", window.DIM) != window.DIM
            ):
                return error(400)
            body = dict(
                model=model, input=q["input"], dimensions=window.DIM, input_type=role
            )
            meta["role"] = role
        else:
            body = dict(
                model=model,
                documents=q["documents"],
                query=q["query"],
                top_n=q.get("top_n"),
            )

        def args():
            return {"json": body}

    t = time.monotonic()

    async def fetch():
        async with ClientSession(
            timeout=ClientTimeout(
                total=asr_timeout if kind == ASR else retrieval_timeout, connect=9
            ),
            trust_env=False,
        ) as cl:
            headers = {"Authorization": up}
            budget = admission.max_wait

            async def probe():
                return await policy.read_quota(
                    cl, URL, headers, tls, kind, admission.observe
                )

            async def submit():
                nonlocal budget
                if kind == ASR:
                    async with audio_lock:
                        return await audio()
                urgent = kind == RANK or meta.get("role") == "query"
                while True:
                    started = time.monotonic()
                    async with admission.slot(
                        kind, urgent, probe, meta, started + budget
                    ):
                        async with shared:
                            budget -= time.monotonic() - started
                            if budget <= 0:
                                raise policy.Busy()
                            meta["attempts"] += 1
                            async with cl.post(
                                URL + path,
                                ssl=tls,
                                headers=headers,
                                allow_redirects=False,
                                **args(),
                            ) as r:
                                if r.status == 200:
                                    return await r.json(content_type=None)
                                delay = None
                                if r.status == 429:
                                    try:
                                        delay = policy.retry_delay(
                                            429,
                                            r.headers,
                                            await r.json(content_type=None),
                                            meta["retries"],
                                        )
                                    except (ValueError, UnicodeError):
                                        pass
                                if delay is None or delay >= budget:
                                    return error(
                                        r.status
                                        if r.status in (400, 413, 429, 503, 504)
                                        else 502
                                    )
                    # The preceding POST was refused before inference. Leave both
                    # execution slots before the backoff, then rejoin fairly.
                    budget -= delay
                    meta["retries"] += 1
                    admission.stats["retries"] += 1
                    await asyncio.sleep(delay)

            async def audio():
                for attempt in range(4):
                    async with (
                        shared,
                        cl.post(
                            URL + path,
                            ssl=tls,
                            headers={"Authorization": up},
                            allow_redirects=False,
                            **args(),
                        ) as r,
                    ):
                        if r.status == 200:
                            return await r.json(content_type=None)
                        pause = None
                        if r.status == 429:
                            try:
                                pause = audio_delay(
                                    r.status,
                                    r.headers,
                                    await r.json(content_type=None),
                                    attempt,
                                )
                            except (ValueError, UnicodeError):
                                pass
                        if pause is None:
                            print("gateway", model, r.status, flush=True)
                            return error(
                                r.status
                                if r.status in (400, 413, 429, 503, 504)
                                else 502
                            )
                    print("admission wait", model, attempt + 1, flush=True)
                    await asyncio.sleep(pause)

            if kind != EMB:
                return await submit()
            try:
                async with planning:
                    size, layout = await asyncio.to_thread(
                        window.plan, body["input"], role
                    )
            except OverflowError:
                return error(413)
            if size == len(layout):
                return await submit()
            meta["pieces"] = len(layout)
            meta["extra_pieces"] = len(layout) - size
            replies = []
            for k in range(0, len(layout), 8):
                batch = layout[k : k + 8]
                body["input"] = [text for _, text, _ in batch]
                response = await submit()
                if isinstance(response, web.StreamResponse):
                    return response
                replies.append((len(batch), response))
            return window.merge(size, layout, replies)

    if kind != ASR:
        meta.update(attempts=0, retries=0, queue_ms=0)
    try:
        data = await asyncio.wait_for(
            fetch(), timeout=asr_timeout + 5 if kind == ASR else retrieval_timeout + 3
        )
    except policy.Busy:
        print(
            json.dumps(
                dict(
                    model=model,
                    code=429,
                    reason="local_wait",
                    ms=round(1000 * (time.monotonic() - t)),
                    **meta,
                )
            ),
            flush=True,
        )
        raise
    if isinstance(data, web.StreamResponse) and kind != ASR:
        print(
            json.dumps(
                dict(
                    model=model,
                    code=data.status,
                    reason="gateway",
                    ms=round(1000 * (time.monotonic() - t)),
                    **meta,
                )
            ),
            flush=True,
        )
    if isinstance(data, web.StreamResponse):
        return data
    if kind in (EMB, NEMO):
        if not data["data"] or not all(
            len(v["embedding"]) == window.DIM for v in data["data"]
        ):
            return error(502)
        meta["size"] = len(data["data"])
    if model == ALIGN:
        meta["words"] = len(data["words"])
        data = timed(data)
        meta["segments"] = len(data["segments"])
    print(
        json.dumps(
            dict(
                via="gateway",
                model=model,
                ms=round(1000 * (time.monotonic() - t)),
                **meta,
            )
        ),
        flush=True,
    )
    return web.json_response(data, headers={"Cache-Control": "no-store"})


async def alive(req):
    return web.Response(text="ok")


async def status(req):
    if req.remote != "127.0.0.1":
        raise web.HTTPNotFound()
    return web.json_response(
        dict(
            wait=len(admission.waiters),
            executing=len(admission.running),
            stats=dict(admission.stats),
        )
    )


app = web.Application(client_max_size=52 * 1024**2)
app.router.add_get("/health", alive)
app.router.add_get("/admission", status)
for route in set(routes.values()):
    app.router.add_post("/v1/" + route, handler)
if __name__ == "__main__":
    web.run_app(
        app,
        shutdown_timeout=max(asr_timeout, retrieval_timeout) + 20,
        host="0.0.0.0",
        port=8794,
        access_log=None,
        handler_cancellation=True,
    )
