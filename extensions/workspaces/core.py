import fcntl
import hashlib
import json
import os
import re
import subprocess
import uuid
from pathlib import Path

if not __debug__:
    raise RuntimeError("Runtime checks are required. Do not use python -O.")
os.umask(0o077)
base = Path(__file__).resolve().parent
vault = Path(os.environ["WK_STATE"]).resolve()
if not vault.is_absolute() or vault.is_relative_to(base.parents[1]):
    raise RuntimeError("Choose a private WK_STATE directory outside the source tree")
vault.mkdir(mode=0o700, parents=True, exist_ok=True)
assert vault.stat().st_uid == os.geteuid() and vault.stat().st_mode & 0o077 == 0
source_id = int(os.environ["WK_SOURCE_SPACE"])
assert source_id > 0
app = os.environ.get("WK_APP_CONTAINER", "weknora-app")
D = ["docker"]
B = D + ["-H", os.environ.get("WK_SANDBOX_ENGINE", "")]
db = D + [
    "exec",
    "-i",
    os.environ.get("WK_DB_CONTAINER", "weknora-postgres"),
    "psql",
    "-XqAt",
    "-v",
    "ON_ERROR_STOP=1",
    "-U",
    os.environ.get("PGUSER", "weknora"),
    "-d",
    os.environ.get("PGDATABASE", "weknora"),
]


def run(args, **kw):
    return subprocess.check_output(args, timeout=90, **kw)


def sql(q, write=False):
    pre = "begin;set local lock_timeout='3s';" if write else "begin read only;"
    p = subprocess.run(
        db,
        input=pre
        + "set local statement_timeout='20s';\n"
        + q
        + ("\n" if q.rstrip().endswith("rollback;") else "\ncommit;"),
        text=True,
        capture_output=True,
        timeout=45,
    )
    if p.returncode:
        why = re.findall(r'(?:ERROR|DETAIL):\s*([a-zA-Z0-9_.()" -]{1,82})', p.stderr)
        raise RuntimeError("DB rolled back: " + str(why[:2]))
    return p.stdout.strip()


def grab(q):
    return json.loads(sql("select coalesce(json_agg(t),'[]') from (" + q + ") t;"))


def read(p):
    return json.loads(p.read_bytes())


def save(p, x):
    f = p.with_suffix(".new")
    f.write_text(json.dumps(x, ensure_ascii=False, indent=1))
    f.replace(p)


def sha(b):
    return hashlib.sha256(b).hexdigest()


def check(v):
    assert str(uuid.UUID(v)) == v
    return v


def s(v):
    return "'" + str(v).replace("'", "''") + "'"


def j(x):
    return s(json.dumps(x, ensure_ascii=False)) + "::jsonb"


def newid():
    return str(uuid.uuid4())


def lock():
    f = (vault / "run.lock").open("a")
    fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
    return f


legacy = os.environ.get("WK_SKILL_SHA256", "")
skills = json.loads(os.getenv("WK_SKILLS_JSON", "{}"))
assert isinstance(skills, dict) and len(skills) <= 16 and not (legacy and skills)
if legacy:
    skills = {"guizang-ppt-skill": legacy}
for name, digest in skills.items():
    assert re.fullmatch("[a-z0-9][a-z0-9_-]{0,63}", name) and re.fullmatch(
        "[a-f0-9]{64}", digest
    )
HASH = sha(json.dumps(skills, sort_keys=True).encode()) if skills else ""


def check_worker():
    assert re.fullmatch("[0-9a-f]{64}", HASH)
    assert B[-1].startswith("unix:///") and B[-1] != "unix:///var/run/docker.sock"
    assert re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]+", app)
    assert read(vault / "seed.json")["skill_hash"] == HASH
    assert read(vault / "seed.json")["source_id"] == source_id


root = "/opt/weknora/tenant/skills"


def boxid(image):
    return run(B + ["image", "inspect", "--format", "{{.Id}}", image]).decode().strip()


def statenv():
    return (
        json.loads(run(D + ["inspect", "--format", "{{json .State}}", app]))["Status"]
        == "running"
    )
