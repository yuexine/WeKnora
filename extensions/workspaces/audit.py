"""Check a privately approved skill archive, then bake clean image layers."""

import hashlib
import io
import re
import stat
import subprocess
import tempfile
import zipfile
from pathlib import Path, PurePosixPath

from core import (
    HASH,
    B,
    D,
    app,
    boxid,
    check_worker,
    grab,
    lock,
    read,
    root,
    skills,
    run,
    save,
    sha,
    source_id,
    statenv,
    vault,
)

check_worker()
held = lock()
assert statenv()
seed = read(vault / "seed.json")
assert seed["source_id"] == source_id
approved = {b["config"]["docker"]["image"] for b in seed["boxes"]}
assert len(approved) == len(seed["boxes"]) and all(
    re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_/.:@-]*", name) for name in approved
)
vault.mkdir(mode=0o700, exist_ok=True)


def inspect_bundle(skill, digest):
    zz = grab(f"""select r.physical_path,r.size,r.content_hash,c.bundle_sha256,c.id,(select string_agg(distinct k,',') from jsonb_object_keys(b.config) as k) keys
    from resources r join tenant_skill_catalog c on 'resource://'||r.handle=c.bundle_ref join storage_backends b on b.id=r.storage_backend_id where c.tenant_id={source_id} and c.name='{skill}' and c.deleted_at is null and r.tenant_id=c.tenant_id and r.state='active' and r.deleted_at is null and b.provider='local'""")
    assert len(zz) == 1
    ref = zz[0]
    path = ref["physical_path"].split("local://")[-1]
    assert re.fullmatch(rf"{source_id}/exports/[0-9a-f-]+_[0-9]+\.zip", path)
    zipdata = subprocess.check_output(
        D + ["exec", app, "cat", "/data/files/" + path],
        timeout=25,
        stderr=subprocess.DEVNULL,
    )
    assert (
        len(zipdata) == ref["size"]
        and hashlib.sha256(zipdata).hexdigest() == ref["bundle_sha256"]
    )
    z = zipfile.ZipFile(io.BytesIO(zipdata))
    assert (
        len(z.infolist()) < 180 and sum(x.file_size for x in z.infolist()) < 120_000_000
    )

    assert sha(zipdata) == digest == ref["content_hash"]
    catalog = grab(
        f"select name,version,description,instructions,bundle_sha256 from tenant_skill_catalog where tenant_id={source_id} and name='{skill}' and deleted_at is null"
    )[0]
    assert catalog["bundle_sha256"] == digest
    assert not any(
        "resource://" in str(v) or "/home/" in str(v) for v in catalog.values()
    )
    scanned = set()
    scripts = []
    report = dict(sha=digest, static=True, executed=False, bytes=len(zipdata))
    prefix = PurePosixPath(z.infolist()[0].filename).parts[0]
    for f in z.infolist():
        path = PurePosixPath(f.filename)
        assert (
            not path.is_absolute()
            and ".." not in path.parts
            and "\\" not in f.filename
            and path.parts[0] == prefix
            and not f.flag_bits & 1
        )
        assert stat.S_IFMT(f.external_attr >> 16) in (0, stat.S_IFDIR, stat.S_IFREG)
        if f.is_dir():
            continue
        assert path not in scanned and len(path.parts) > 1
        scanned.add(path)
        data = z.read(f)
        if path.suffix in (".png", ".webp"):
            assert data.startswith(b"\x89PNG") or data[8:12] == b"WEBP"
            continue
        if path.suffix.lower() == ".pptx":
            with zipfile.ZipFile(io.BytesIO(data)) as slides:
                assert "ppt/presentation.xml" in slides.namelist()
                assert not any(
                    n.lower().endswith(
                        (".exe", ".vbs", "vbaproject.bin", ".js", ".bat", ".ps1")
                    )
                    for n in slides.namelist()
                )
            continue
        txt = data.decode()
        if path.suffix == ".py":
            assert not re.search(
                r"shell\s*=\s*True|os\.system\(|\b(?:requests|socket|urllib|httpx)\b",
                txt,
            )
        assert not re.search(
            r'(?i)BEGIN .*PRIVATE KEY|sk-[a-z0-9_-]{24,}|AKIA[0-9A-Z]{16}|ghp_[a-zA-Z0-9]{32,}|(?:api_?key|access_?token|password)[\s:=]+["\x27]?[A-Za-z0-9_/+=-]{16,}',
            txt,
        )
        if path.suffix in (".js", ".mjs", ".html"):
            assert not re.search(
                r"child_process|spawnSync|execSync|process\.env|XMLHttpRequest|sendBeacon|WebSocket|fetch\(",
                txt,
            )
            scripts.append(path.name)
    assert PurePosixPath(prefix, "SKILL.md") in scanned
    report.update(files=len(scanned), scripts=scripts, hit_secrets=False, symlinks=0)
    (vault / (skill + ".zip")).write_bytes(zipdata)
    save(vault / (skill + ".json"), catalog)
    return report, {str(Path(*p.parts[1:])): z.read(p.as_posix()) for p in scanned}


payloads = {}
reports = {}
for skill, digest in skills.items():
    reports[skill], payloads[skill] = inspect_bundle(skill, digest)
save(vault / "audit.json", dict(sha=HASH, packages=reports))
# Never inherit the workspace filesystem or admin image. Bake only vetted skill
# package bytes on clean, pinned images; no package script runs during build.
images = {}
for row in grab(
    f"select id,config from tenant_sandbox_configs where tenant_id={source_id} and deleted_at is null"
):
    cfg = row["config"]
    assert (
        cfg["docker"]["network_mode"] == "none" and cfg["allocation_mode"] == "session"
    )
    img = cfg["docker"]["image"]
    assert img in approved
    fingerprint = cfg["skill_image"]["owner_fingerprint"]
    assert re.fullmatch("[0-9a-f]{64}", fingerprint)
    baseid = boxid(img)
    tag = "wk-custom/skill-seed:" + HASH[:12] + "-" + baseid[7:19]
    with tempfile.TemporaryDirectory(dir=vault) as tmp:
        work = Path(tmp)
        for skill, files in payloads.items():
            for rel, content in files.items():
                item = work / "payload" / skill / rel
                item.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
                item.write_bytes(content)
                item.chmod(0o644)
        for d in (work / "payload").rglob("*"):
            if d.is_dir():
                d.chmod(0o755)
        (work / "payload").chmod(0o755)
        (work / "Dockerfile").write_text(
            f'FROM {img}\nCOPY payload/ {root}/\nLABEL wk-custom.skill-seed="{HASH}"\n'
        )
        assert boxid(img) == baseid
        run(
            B + ["build", "--pull=false", "--network=none", "-q", "-t", tag, str(work)],
            stderr=subprocess.PIPE,
        )
    assert boxid(img) == baseid
    pin = boxid(tag)
    for skill, files in payloads.items():
        path = root + "/" + skill + "/SKILL.md"
        test = (
            run(
                B
                + [
                    "run",
                    "--rm",
                    "--pull",
                    "never",
                    "--read-only",
                    "--network",
                    "none",
                    "--cap-drop",
                    "ALL",
                    "--security-opt",
                    "no-new-privileges",
                    "--memory",
                    "96m",
                    "--pids-limit",
                    "20",
                    "--cpus",
                    "0.3",
                    "--entrypoint",
                    "/bin/sh",
                    pin,
                    "-ec",
                    "test -f " + path + "; sha256sum " + path,
                ],
                stderr=subprocess.PIPE,
            )
            .decode()
            .split()[0]
        )
        assert test == sha(files["SKILL.md"])
    images[img] = dict(tag=tag, pin=pin, base_id=baseid, fingerprint=fingerprint)
    print("clean seed", img, "OK", flush=True)
assert set(images) == approved
save(vault / "images.json", images)
print("package metadata, manifest, isolated images OK")
