"""Workspace branding. Private API on the Compose networks, no host port."""

import time, threading
import base64, hashlib, http.client, io, json, logging, os, re, tempfile, unicodedata
from pathlib import Path

import psycopg
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import FileResponse, JSONResponse
from fastapi.concurrency import run_in_threadpool
from PIL import Image

api = FastAPI(openapi_url=None, docs_url=None, redoc_url=None)
folder = Path("/data/files/branding")
images = ("logo", "logo_dark", "favicon")
default = dict(system_name="WeKnora", logo="", logo_dark="", favicon="")
path = "/api/v1/branding/assets/"
pattern = re.compile("[a-f0-9]{64}[.]png")
limit = 7 * 1024 * 1024
Image.MAX_IMAGE_PIXELS = 1024 * 512


def db():
    return psycopg.connect(
        host=os.environ["PGHOST"],
        user="wk_brand_api",
        dbname=os.getenv("PGDATABASE", "weknora"),
        password=os.environ["WK_BRAND_DB"],
        connect_timeout=3,
        options="-c statement_timeout=4000 -c lock_timeout=2000",
    )


def current(c):
    result = default.copy()
    version = hashlib.sha256()
    for key, val, updated in c.execute(
        "select * from wk_brand.read_settings() order by 1"
    ):
        short = key.removeprefix("branding.")
        if short not in default or not isinstance(val, str):
            raise RuntimeError("unexpected brand row")
        if short in images and val:
            if not pattern.fullmatch(val):
                raise RuntimeError("invalid brand asset id")
            val = path + val
        result[short] = val
        version.update(json.dumps([key, val, str(updated)]).encode())
    return dict(result, revision=version.hexdigest())


# Single process. Collapse anonymous page and asset reads into one short-lived snapshot.
cache_lock = threading.Lock()
cached = None
expires = 0


def public():
    global cached, expires
    with cache_lock:
        if cached is None or time.monotonic() >= expires:
            with db() as c:
                cached = current(c)
            expires = time.monotonic() + 10
        return cached


def admin(token):
    if not re.fullmatch(r"Bearer [A-Za-z0-9_.-]{16,8192}", token):
        raise HTTPException(401)
    for route in ("/api/v1/auth/me", "/api/v1/system/admin/settings-summary"):
        conn = http.client.HTTPConnection(
            os.getenv("APP_HOST", "app"), int(os.getenv("APP_PORT", "8080")), timeout=5
        )
        try:
            conn.request(
                "GET",
                route,
                headers={"Authorization": token, "Accept": "application/json"},
            )
            r = conn.getresponse()
            if r.status in (401, 403):
                raise HTTPException(r.status)
            if r.status != 200:
                raise HTTPException(503)
            body = json.loads(r.read(512 * 1024))
            if route.endswith("/me"):
                user = body["data"]["user"]
                if user.get("is_system_admin") is not True:
                    raise HTTPException(403)
                uid = user["id"]
                if not re.fullmatch("[0-9a-f-]{36}", uid):
                    raise HTTPException(403)
        finally:
            conn.close()
    return uid


def png(value, key):
    prefix = "data:image/png;base64,"
    if not value.startswith(prefix):
        raise HTTPException(400)
    try:
        data = base64.b64decode(value[len(prefix) :], validate=True)
        if len(data) > 2359296:
            raise ValueError()
        with Image.open(io.BytesIO(data), formats=["PNG"]) as img:
            w, h = img.size
            if (
                w > 1024
                or h > 512
                or getattr(img, "is_animated", False)
                or (key == "favicon" and (w != h or w > 256))
            ):
                raise ValueError()
            rgba = img.convert("RGBA")
            if not rgba.getbbox():
                raise ValueError()
            out = io.BytesIO()
            # Drop text chunks, ICC and EXIF. Re-encode only decoded pixels.
            Image.frombytes("RGBA", (w, h), rgba.tobytes()).save(out, format="PNG")
            return out.getvalue()
    except Exception:
        raise HTTPException(400) from None


def persist(data):
    filename = hashlib.sha256(data).hexdigest() + ".png"
    dest = folder / filename
    if dest.is_file() and dest.read_bytes() == data:
        return filename
    with tempfile.NamedTemporaryFile(dir=folder, delete=False) as f:
        tmp = Path(f.name)
        try:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
            os.replace(tmp, dest)
        finally:
            tmp.unlink(missing_ok=True)
    return filename


def save(body, uid):
    if (
        type(body) is not dict
        or set(body) != set(default) | {"revision"}
        or not all(type(v) is str for v in body.values())
    ):
        raise HTTPException(400)
    name = body["system_name"].strip()
    if not 1 <= len(name) <= 40 or any(
        unicodedata.category(ch) in ("Cc", "Cf", "Cs") or ch in "<>" for ch in name
    ):
        raise HTTPException(400)
    uploads = {k: png(body[k], k) for k in images if body[k].startswith("data:")}
    with db() as c:
        c.execute("select pg_advisory_xact_lock(3312028109)")
        old = current(c)
        if old["revision"] != body["revision"]:
            raise HTTPException(409)
        for k in images:
            if body[k] and k not in uploads and body[k] != old[k]:
                raise HTTPException(400)
        values = {k: body[k].removeprefix(path) for k in images}
        values.update({k: persist(v) for k, v in uploads.items()})
        for k, v in dict(values, system_name=name).items():
            c.execute(
                "select wk_brand.set_value(%s,%s,%s)",
                ("branding." + k, None if v == default[k] else v, uid),
            )
        result = current(c)
    global cached
    with cache_lock:
        cached = None
    logging.getLogger("uvicorn.error").info(
        "brand saved by %s revision %s", uid, result["revision"][:12]
    )
    return result


@api.exception_handler(Exception)
async def unavailable(request, exc):
    return JSONResponse({"error": "Branding unavailable"}, status_code=503)


@api.get("/health")
def health():
    with db() as c:
        current(c)
    if not os.access(folder, os.W_OK):
        raise HTTPException(503)
    return {"status": "ok"}


@api.get("/api/v1/branding")
def get_brand():
    return JSONResponse(public(), headers={"Cache-Control": "no-store"})


@api.get(path + "{filename}")
def asset(filename: str):
    if not pattern.fullmatch(filename) or not (folder / filename).is_file():
        raise HTTPException(404)
    brand = public()
    if not any(brand[k] == path + filename for k in images):
        raise HTTPException(404)
    return FileResponse(
        folder / filename,
        media_type="image/png",
        headers={
            "X-Content-Type-Options": "nosniff",
            "Content-Security-Policy": "default-src 'none'",
            "Cache-Control": "public, max-age=86400, immutable",
        },
    )


@api.put("/api/v1/system/admin/branding")
async def write(request: Request):
    uid = await run_in_threadpool(admin, request.headers.get("authorization", ""))
    if (
        request.headers.get("content-type", "").split(";")[0].lower()
        != "application/json"
    ):
        raise HTTPException(415)
    raw = bytearray()
    async for part in request.stream():
        raw.extend(part)
        if len(raw) > limit:
            raise HTTPException(413)
    try:
        body = json.loads(raw)
    except (ValueError, RecursionError):
        raise HTTPException(400)
    return await run_in_threadpool(save, body, uid)
