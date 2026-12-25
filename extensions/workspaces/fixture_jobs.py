"""Synthetic worker test. Invoked by test.sh in a throwaway database."""

import os
import tempfile
from pathlib import Path
from unittest.mock import patch
import jobs
from core import read, save, sha, sql, grab, vault


def verify():
    assert os.getenv("WK_DISPOSABLE_FIXTURE") == "1"
    seed = read(vault / "seed.json")
    (target,) = grab(
        "select tenant_id,boxmap,default_storage_backend_id backend from wk_defaults.spaces join tenants on id=tenant_id where tenant_id=7"
    )
    ids = target["boxmap"]
    with tempfile.TemporaryDirectory() as path:
        root = Path(path)
        save(root / "seed.json", seed)
        save(
            root / "images.json",
            {
                b["config"]["docker"]["image"]: dict(
                    tag="wk-custom/skill-seed:123456789012-123456789012",
                    pin="fixture",
                    fingerprint="test",
                )
                for b in seed["boxes"]
            },
        )
        skills = {}
        for n in ["presentation", "document"]:
            data = n.encode()
            skills[n] = sha(data)
            (root / (n + ".zip")).write_bytes(data)
            save(
                root / (n + ".json"),
                dict(
                    name=n,
                    description="",
                    instructions="",
                    bundle_sha256=skills[n],
                    version="1",
                ),
            )

        def fake(args, **kwargs):
            if "inspect" in args:
                return next(
                    i.encode() for i in ids.values() if i.replace("-", "") in args[-1]
                )
            assert "exec" in args or "build" in args
            return b""

        with patch.multiple(
            jobs, vault=root, run=fake, skills=skills, boxid=lambda _: "fixture"
        ):
            jobs.package(target)
        assert (
            sql(
                "select count(*) from tenant_skills k join tenant_skill_snapshots s on k.installed_snapshot_id=s.snapshot_id and k.sandbox_config_id=s.sandbox_config_id join tenant_skill_catalog c on c.id=k.catalog_id join resources r on c.bundle_ref='resource://'||r.handle where k.tenant_id=7 and r.tenant_id=7;"
            )
            == "8"
        )
        assert sql("select count(*) from resources;") == "2"


if __name__ == "__main__":
    verify()
