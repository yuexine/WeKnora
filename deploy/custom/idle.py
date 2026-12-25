"""Check a dedicated rootless Docker engine. Observe unless explicitly enabled."""

import base64, collections, datetime as dt, fcntl, hashlib, json, os, re, secrets, subprocess, time
from pathlib import Path


def call(args, t=10):
    return subprocess.check_output(args, text=True, timeout=t).strip()


def b(*args, t=10):
    return call(["docker", "-H", "unix://" + sock, *args], t)


def db(query):
    return call(["psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-c", query])


def red(*args):
    return call(["redis-cli", "--raw", "-n", os.getenv("REDIS_DB", "0"), *args])


def logwarn(message):
    print("WARNING", message, flush=True)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def read(file):
    return json.loads(file.read_bytes())


def meta(cid):
    x = json.loads(b("inspect", cid))[0]
    q = x["Config"]["Labels"]
    h = x["HostConfig"]
    if (
        q.get("com.weknora.sandbox.managed") != "true"
        or q.get("weknora_provider") != "docker"
    ):
        return
    if (
        x["Id"] != cid
        or not x["State"]["Running"]
        or x["State"]["Paused"]
        or x.get("ExecIDs")
        or x["Mounts"]
        or h["Privileged"]
        or h["NetworkMode"] != "none"
        or h["AutoRemove"]
    ):
        return
    s = q.get("weknora_session_id", "")
    t = q.get("weknora_tenant_id", "")
    cfg = q.get("weknora_sandbox_config_id", "")
    if not re.fullmatch("[1-9][0-9]{0,12}", t) or not all(
        re.fullmatch("[0-9a-f-]{36}", v) for v in [s, cfg]
    ):
        return
    ttl = int(q.get("com.weknora.sandbox.idle-ttl-seconds", "0"))
    if ttl < 900:
        return
    # Include the controller process (docker-init) and sleep only.
    procs = b("top", cid, "-eo", "pid,comm").splitlines()[1:]
    if (
        not procs
        or len(procs) > 2
        or any(
            c.split(None, 1)[-1].strip() not in ("docker-init", "tini", "sleep")
            for c in procs
        )
    ):
        return
    header = call(
        [
            "curl",
            "-fsSI",
            "--max-time",
            "3",
            "--unix-socket",
            sock,
            "http://localhost/containers/"
            + cid
            + "/archive?path=/var/lib/weknora-sandbox-activity",
        ],
        t=5,
    )
    m = next(
        z.split(":", 1)[1].strip()
        for z in header.splitlines()
        if z.lower().startswith("x-docker-container-path-stat:")
    )
    a = json.loads(base64.b64decode(m))
    if a.get("linkTarget") or a["name"] != "weknora-sandbox-activity":
        return
    then = dt.datetime.fromisoformat(a["mtime"].replace("Z", "+00:00")).timestamp()
    started = dt.datetime.fromisoformat(
        x["State"]["StartedAt"].replace("Z", "+00:00")
    ).timestamp()
    age = time.time() - max(then, started)
    if age < ttl:
        return
    return (s, t, cfg, then, started, ttl)


def dbsafe(m):
    s, t, cfg = m[:3]
    return (
        db(f"""select count(*) from sessions s join tenant_sandbox_configs b on b.tenant_id=s.tenant_id and b.id=s.sandbox_config_id and b.deleted_at is null and b.cordoned_at is null
 where s.id='{s}' and s.tenant_id={t} and s.sandbox_config_id='{cfg}' and s.deleted_at is null
 and b.config->>'allocation_mode'='session' and b.sandbox_type='docker'
 and s.updated_at < now()-interval '15 minutes'
 and not exists (select 1 from messages where session_id=s.id and deleted_at is null and (created_at>now()-interval '15 minutes' or (role='assistant' and not is_completed)))
 and not exists (select 1 from tenant_skills sk where sk.deleted_at is null and sk.sandbox_config_id=b.id and sk.status='installing');""")
        == "1"
    )


def lease(cid, m, action, key):
    s, t, config = m[:3]
    base = "weknora:sandbox:session:{" + namespace + ":" + t + ":" + s + "}:"
    script = """
 if ARGV[1]=='release' then
  if redis.call('GET',KEYS[2])==ARGV[3] then return redis.call('DEL',KEYS[2]) end
  return 0
 end
 if redis.call('EXISTS',KEYS[3],KEYS[4],KEYS[5])~=0 then return 0 end
 local row=redis.call('GET',KEYS[1])
 if not row then return 0 end
 local obj=cjson.decode(row)
 if obj.provider~='docker' or obj.sandbox_id~=ARGV[2] or obj.session_id~=ARGV[4] or obj.config_id~=ARGV[5] or tostring(obj.tenant_id)~=ARGV[6] then return 0 end
 if ARGV[1]=='check' then
  if redis.call('GET',KEYS[2])==ARGV[3] and redis.call('PTTL',KEYS[2])>6000 then return 1 end
  return 0
 end
 if redis.call('EXISTS',KEYS[2])~=0 then return 0 end
 if ARGV[1]=='acquire' then redis.call('SET',KEYS[2],ARGV[3],'PX',18000,'NX') end
 return 1"""
    return (
        red(
            "EVAL",
            script,
            "5",
            *[
                base + k
                for k in ("binding", "create-lock", "turn", "activity", "rewind")
            ],
            action,
            cid,
            key,
            s,
            config,
            t,
        )
        == "1"
    )


def sweep(apply):
    with (ops / "sweep.lock").open("a") as f:
        fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        sweep_locked(apply)


def sweep_locked(apply):
    state = ops / "idle.json"
    prior = read(state) if state.exists() else {}
    new = {}
    counts = collections.Counter()
    ids = b(
        "ps", "-q", "--no-trunc", "--filter", "label=com.weknora.sandbox.managed=true"
    ).split()
    counts["running"] = len(ids)
    for cid in ids:
        try:
            assert re.fullmatch("[a-f0-9]{64}", cid)
            m = meta(cid)
            if not m:
                counts["busy_or_recent"] += 1
                continue
            if not dbsafe(m):
                counts["not_idle_db"] += 1
                continue
            if not lease(cid, m, "observe", "-"):
                counts["leased_or_unknown"] += 1
                continue
            name = sha(cid.encode())
            mark = sha(repr(m).encode())
            now = time.time()
            prev = prior.get(name, {})
            new[name] = {"mark": mark, "time": now}
            if (
                not apply
                or prev.get("mark") != mark
                or now - prev.get("time", 0) < 45
                or now - prev.get("time", 0) > 540
            ):
                counts["observed"] += 1
                continue
            if meta(cid) != m or not dbsafe(m):
                continue
            token = secrets.token_hex(20)
            if not lease(cid, m, "acquire", token):
                continue
            try:
                if meta(cid) == m and lease(cid, m, "check", token):
                    # TERM only. No forced kill, rm, prune, binding or user-file deletion.
                    b("kill", "--signal=TERM", cid, t=4)
                    counts["idle_term"] += 1
                    del new[name]
            finally:
                lease(cid, m, "release", token)
        except Exception as e:
            counts["skipped_" + type(e).__name__] += 1
    tmp = state.with_suffix(".tmp")
    tmp.write_text(json.dumps(new))
    os.replace(tmp, state)
    print(dt.datetime.now(dt.timezone.utc), "idle", dict(counts), flush=True)
    if any(k.startswith("skipped_") or k == "leased_or_unknown" for k in counts):
        logwarn("idle check skipped, active or unknown state")


if __name__ == "__main__":
    os.umask(0o077)
    ops = Path(os.environ["WK_STATE"]).resolve(strict=True)
    sock = os.environ["WK_SANDBOX_ENGINE"].removeprefix("unix://")
    namespace = os.environ["WK_SANDBOX_NAMESPACE"]
    if (
        not re.fullmatch(r"[a-zA-Z0-9_-]+", namespace)
        or not Path(sock).is_absolute()
        or not Path(sock).is_socket()
        or Path(sock).resolve() == Path("/var/run/docker.sock").resolve()
        or "name=rootless" not in b("info", "--format", "{{json .SecurityOptions}}")
    ):
        raise SystemExit("requires a dedicated rootless engine and a session namespace")
    sweep(os.getenv("WK_IDLE_APPLY") == "true")
