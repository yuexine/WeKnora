"""Install only the approved bundle into new managed workspaces. No customer input is run."""

import datetime
import re
import secrets
import subprocess
import sys

from core import (
    HASH,
    B,
    D,
    app,
    boxid,
    check,
    check_worker,
    grab,
    j,
    lock,
    newid,
    read,
    run,
    s,
    save,
    sha,
    skills,
    source_id,
    sql,
    statenv,
    vault,
)


def pending():
    return grab("""select j.tenant_id,j.boxmap,t.default_storage_backend_id backend from wk_defaults.spaces j join tenants t on j.tenant_id=t.id and t.deleted_at is null and t.status='active'
 join storage_backends b on b.id=t.default_storage_backend_id and b.tenant_id=t.id and b.provider='local' and b.source='env' and b.deleted_at is null
 where j.skill_state='pending' and j.tenant_id<>(select (cfg->>'source_id')::bigint from wk_defaults.seed where revision=1) order by j.provisioned limit 6""")


def package(t):
    tenant = int(t["tenant_id"])
    assert tenant > 0 and tenant != source_id
    backend = check(t["backend"])
    old = vault / ("install-" + str(tenant) + ".json")
    pin = read(vault / "images.json")
    ids = sorted(map(check, t["boxmap"].values()))
    assert ids and len(set(ids)) == len(ids) == len(pin)
    configs = grab(
        f"select id,config from tenant_sandbox_configs where tenant_id={tenant} and deleted_at is null and cordoned_at is null"
    )
    configs = {check(v["id"]): v["config"] for v in configs if v["id"] in ids}
    assert sorted(configs) == ids
    assert (
        sql(
            f"select count(*) from tenant_skill_catalog where tenant_id={tenant} and deleted_at is null;"
        )
        == "0"
    )
    if not old.exists():
        plan = dict(
            tid=tenant,
            backend=backend,
            packages={
                name: dict(
                    handle=secrets.token_urlsafe(16), resource=newid(), catalog=newid()
                )
                for name in skills
            },
            boxes={
                i: dict(snap=newid(), skids={name: newid() for name in skills})
                for i in ids
            },
        )
        save(old, plan)
    plan = read(old)
    assert (
        plan["tid"] == tenant
        and plan["backend"] == backend
        and set(plan["boxes"]) == set(ids)
    )
    handles = {name: plan["packages"][name]["handle"] for name in skills}
    statements = [
        f"""update wk_defaults.spaces set skill_state='ready',installed=now(),bundle_handles={j(handles)}
  where tenant_id={tenant} and skill_state='pending' and boxmap={j(t["boxmap"])} and exists(select 1 from tenants where id={tenant} and deleted_at is null and default_storage_backend_id='{backend}');
 if not found then raise exception 'workspace changed'; end if;
"""
    ]
    for skill, digest in skills.items():
        package_plan = plan["packages"][skill]
        buf = (vault / (skill + ".zip")).read_bytes()
        assert sha(buf) == digest
        handle = package_plan["handle"]
        assert re.fullmatch("[a-zA-Z0-9_-]{22}", handle)
        cid = check(package_plan["catalog"])
        rid = check(package_plan["resource"])
        leaf = rid + ".zip"
        rel = str(tenant) + "/exports/" + leaf
        location = "storage://" + backend + "/local://" + rel
        utc = (
            datetime.datetime.now(datetime.timezone.utc)
            .isoformat()
            .replace("+00:00", "Z")
        )
        meta = read(vault / (skill + ".json"))
        assert meta["name"] == skill and meta["bundle_sha256"] == digest
        # Use the application's local data volume and write a new path with its own backend and handle.
        # Reject symlinks and existing files of a different digest. No host paths are accepted.
        write = r"""set -eu; umask 027; cd /data/files
     case "$1" in *[!0-9]*|'') exit 1;; esac
     for d in "$1" "$1/exports"; do
       test ! -L "$d"
       if ! test -d "$d"; then mkdir -m 750 "$d"; fi
     done
     cd "$1/exports"; test ! -L "$2"
     tmp=$(mktemp .wk-ppt.XXXXXX)
     trap 'rm -f "$tmp"' EXIT
     cat >"$tmp"
     test "$(sha256sum "$tmp" | cut -d' ' -f1)" = "$3"
     if ! test -e "$2"; then ln "$tmp" "$2"; fi
     test -f "$2" && test "$(sha256sum "$2"|cut -d' ' -f1)" = "$3" """
        run(
            D
            + [
                "exec",
                "-i",
                "-u",
                "appuser",
                app,
                "sh",
                "-ec",
                write,
                "sh",
                str(tenant),
                leaf,
                digest,
            ],
            input=buf,
        )
        statements.append(f""" insert into resources(id,handle,tenant_id,storage_backend_id,provider,physical_path,location_hash,kind,mime_type,original_name,size,content_hash,lifecycle,state)
 values('{rid}','{handle}',{tenant},'{backend}','local','{location}','{sha(location.encode())}','file','application/zip','{leaf}',{len(buf)},'{digest}','persistent','active');
 insert into tenant_skill_catalog(id,tenant_id,name,version,description,instructions,bundle_ref,bundle_sha256,created_at,updated_at)
 values('{cid}',{tenant},'{skill}',{s(meta["version"] or "")},{s(meta["description"])},{s(meta["instructions"])},'resource://{handle}','{digest}',now(),now());""")
    for bid, part in plan["boxes"].items():
        cfg = configs[bid]
        img = cfg["docker"]["image"]
        assert (
            cfg.get("skill_image") is None
            and cfg["docker"]["network_mode"] == "none"
            and cfg.get("allocation_mode") == "session"
        )
        seed = pin[img]
        assert re.fullmatch(
            r"wk-custom/skill-seed:[a-f0-9]{12}-[a-f0-9]{12}", seed["tag"]
        )
        assert boxid(seed["tag"]) == seed["pin"]
        assert cfg == next(
            b["config"]
            for b in read(vault / "seed.json")["boxes"]
            if b["config"]["docker"]["image"] == img
        )
        snap = check(part["snap"])
        name = "weknora-sk-t%d-%s-g1-%s" % (tenant, bid.replace("-", ""), snap[:8])
        image = "weknora-skill/" + name
        file = (
            "FROM "
            + seed["tag"]
            + '\nLABEL com.weknora.sandbox.skill-snapshot="true" wk-custom.scope="'
            + str(tenant)
            + '" wk-custom.sandbox="'
            + bid
            + '"\n'
        ).encode()
        run(
            B + ["build", "-q", "--pull=false", "--network=none", "-t", image, "-"],
            input=file,
            stderr=subprocess.PIPE,
        )
        assert (
            run(
                B
                + [
                    "image",
                    "inspect",
                    "--format",
                    '{{index .Config.Labels "wk-custom.sandbox"}}',
                    image,
                ]
            )
            .decode()
            .strip()
            == bid
        )
        snapdata = dict(
            snapshot_id=image,
            generation=1,
            built_at=utc,
            base_template_id=img,
            owner_fingerprint=seed["fingerprint"],
        )
        statements.append(f"""update tenant_sandbox_configs set config=jsonb_set(config,'{{skill_image}}',{j(snapdata)}),updated_at=now() where id='{bid}' and tenant_id={tenant} and config={j(cfg)} and deleted_at is null;
  if not found then raise exception 'sandbox changed';end if;
  """)
        for skill in skills:
            skid = check(part["skids"][skill])
            cid = check(plan["packages"][skill]["catalog"])
            statements.append(f"""insert into tenant_skills(id,tenant_id,sandbox_config_id,name,version,description,instructions,bundle_ref,bundle_sha256,enabled,installed_snapshot_id,status,catalog_id)
  select '{skid}',tenant_id,'{bid}',name,version,description,instructions,'',bundle_sha256,true,'{image}','ready',id from tenant_skill_catalog where id='{cid}' and tenant_id={tenant};
  if not found then raise exception 'missing catalog'; end if;""")
        statements.append(f"""insert into tenant_skill_snapshots(id,tenant_id,sandbox_config_id,generation,trigger,state,skill_id,snapshot_id,parent_snapshot_id,planned_name)
  values('{snap}',{tenant},'{bid}',1,'install','active','{skid}','{image}','','{name}');""")
    delim = "$wk" + secrets.token_hex(10) + "$"
    sql(
        "DO " + delim + " begin\n" + "\n".join(statements) + "\nend;" + delim + ";",
        True,
    )
    assert sql(
        f"select count(*) from tenant_skills where tenant_id={tenant} and deleted_at is null and status='ready';"
    ) == str(len(skills) * len(ids))
    print(
        "workspace",
        tenant,
        len(skills),
        "skills ready on",
        len(ids),
        "images",
        flush=True,
    )


def main():
    check_worker()
    held = lock()
    assert (
        sql("select cfg->>'skill_hash' from wk_defaults.seed where revision=1;") == HASH
    )
    todo = pending()
    if not todo:
        return
    assert statenv()
    bad = 0
    for t in todo:
        try:
            package(t)
        except Exception as ex:
            bad += 1
            print(
                "provisioning paused for",
                t["tenant_id"],
                type(ex).__name__,
                str(ex)[:80] if isinstance(ex, RuntimeError) else "",
                flush=True,
            )
            if "--check" in sys.argv:
                raise
    if bad:
        sys.exit(1)


if __name__ == "__main__":
    main()
