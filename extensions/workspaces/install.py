"""Prepare a reviewable private preset. Apply once to new spaces and explicit empty targets."""

import argparse
import os
from urllib.parse import urlsplit

from core import (
    skills,
    HASH,
    base,
    grab,
    j,
    lock,
    re,
    read,
    save,
    sha,
    source_id,
    sql,
    vault,
)


def public_origin(url):
    parsed = urlsplit(url)
    assert parsed.scheme in ("https", "http") and parsed.hostname
    assert not (parsed.username or parsed.password or parsed.query or parsed.fragment)
    return url


def template():
    (info,) = grab(
        f"select default_settings,parser_engine_config from tenants where id={source_id} and deleted_at is null"
    )
    keys = "chat_model_id utility_model_id embedding_model_id rerank_model_id vlm_model_id asr_model_id".split()
    defaults = {k: info["default_settings"][k] for k in keys}
    assert (
        all(defaults.values())
        and defaults["chat_model_id"] == defaults["utility_model_id"]
    )
    parser = dict(
        paddleocr_vl_endpoint=public_origin(
            info["parser_engine_config"]["paddleocr_vl_endpoint"]
        )
    )
    boxes = grab(
        f"select id,name,description,config from tenant_sandbox_configs where tenant_id={source_id} and deleted_at is null and cordoned_at is null order by id"
    )
    assert len(boxes) > 0
    for box in boxes:
        cfg = box["config"]
        cfg.pop("skill_image", None)
        assert cfg["sandbox_type"] == "docker" and cfg["allocation_mode"] == "session"
        assert cfg["docker"]["network_mode"] == "none"
        assert set(cfg["docker"]) <= set(
            "image cpu_limit pids_limit network_mode memory_limit_mb http_timeout_sec idle_ttl_seconds".split()
        )
        assert set(cfg) <= set(
            "sandbox_type docker allocation_mode default_timeout_sec terminal_idle_disconnect_sec".split()
        )
    baidu_id = os.getenv("WK_BAIDU_PROVIDER_ID", "")
    if baidu_id:
        assert re.fullmatch("[A-Za-z0-9_-]{1,64}", baidu_id)
    (web,) = grab(
        f"select id,name,description,parameters from web_search_providers where tenant_id={source_id} and provider='searxng' and deleted_at is null"
    )
    assert set(web["parameters"]) == {"base_url"}
    public_origin(web["parameters"]["base_url"])
    (reader,) = (
        grab(f"""select id,description,url,advanced_config,usage_instructions from mcp_services
       where tenant_id={source_id} and name='GitHub' and enabled and transport_type='http-streamable'
       and deleted_at is null and headers is null and auth_config is null and env_vars is null""")
    )
    public_origin(reader["url"])
    assert set(reader["advanced_config"]) <= set(
        "timeout retry_count retry_delay".split()
    )
    names = os.getenv("WK_AGENT_NAMES", "知识研究助手,Python 代码助手").split(",")
    assert names and all(re.fullmatch(r"[\w -]{1,64}", name) for name in names)
    selected = ",".join("'" + name + "'" for name in names)
    agents = grab(f"""select id,name,description,avatar,config,is_builtin,runnable_by_viewer from custom_agents
       where tenant_id={source_id} and deleted_at is null and
       ((is_builtin and id in ('builtin-quick-answer','builtin-smart-reasoning','builtin-wiki-researcher','builtin-data-analyst','builtin-skill-installer'))
       or (not is_builtin and name in ({selected}))) order by id""")
    assert len(agents) == 5 + len(names) and {
        a["name"] for a in agents if not a["is_builtin"]
    } == set(names)
    for a in agents:
        c = a["config"]
        assert not any(
            c.get(k)
            for k in (
                "knowledge_bases",
                "image_storage_provider",
                "selected_skills",
                "credentials",
                "api_key",
                "headers",
                "env_vars",
            )
        )
        assert not c.get("sandbox_config_id") or c["sandbox_config_id"] in {
            b["id"] for b in boxes
        }
        assert not c.get("mcp_services") or c["mcp_services"] == [reader["id"]]
        assert (
            not c.get("web_search_provider_id")
            or c["web_search_provider_id"] == web["id"]
            or c["web_search_provider_id"] == baidu_id
        )
        assert not re.search(
            r"(?i)(sk-[\da-z_-]{18,}|resource://|Bearer [\da-z]|password=|/home/|/data/files/|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})",
            c.get("system_prompt", ""),
        )
        assert not a["avatar"] or len(a["avatar"]) < 8
        if a["id"] != "builtin-skill-installer":
            assert c["model_id"] == defaults["chat_model_id"]
    if HASH:
        assert re.fullmatch("[a-f0-9]{64}", HASH)
    return dict(
        source_id=source_id,
        defaults=defaults,
        parser=parser,
        web=web,
        baidu_id=baidu_id,
        reader=reader,
        boxes=boxes,
        agents=agents,
        skill_hash=HASH or None,
        skills=skills,
    )


def main():
    p = argparse.ArgumentParser()
    p.add_argument("mode", choices=["prepare", "check", "apply"])
    p.add_argument("--digest")
    p.add_argument("--target", type=int, action="append", default=[])
    args = p.parse_args()
    held = lock()
    path = vault / "seed.json"
    if args.mode == "prepare":
        if path.exists():
            raise FileExistsError(
                "Choose a new private state directory for a new preset"
            )
        save(path, template())
        print(
            "Review the private seed file before applying. SHA-256",
            sha(path.read_bytes()),
        )
        return
    assert args.digest and args.digest == sha(path.read_bytes())
    seed = read(path)
    assert seed == template(), "Source configuration changed since review"
    targets = set(args.target)
    assert source_id not in targets and all(t > 0 for t in targets)
    if HASH:
        assert read(vault / "audit.json")["sha"] == HASH and all(
            sha((vault / (name + ".zip")).read_bytes()) == digest
            for name, digest in skills.items()
        )
        assert set(read(vault / "images.json")) == {
            b["config"]["docker"]["image"] for b in seed["boxes"]
        }
    statements = [
        (base / "init.sql").read_text(),
        "insert into wk_defaults.seed values(1," + j(seed) + ");",
    ]
    for t in sorted(targets):
        statements.append(f"""do $$ begin
         perform 1 from tenants where id={t} and deleted_at is null
          and coalesce(default_settings,'{{}}')='{{}}' and coalesce(parser_engine_config,'{{}}')='{{}}' for update;
         if not found or exists(select 1 from custom_agents where tenant_id={t} and deleted_at is null)
          or exists(select 1 from mcp_services where tenant_id={t} and deleted_at is null)
          or exists(select 1 from web_search_providers where tenant_id={t} and deleted_at is null)
          or exists(select 1 from tenant_sandbox_configs where tenant_id={t} and deleted_at is null)
          then raise exception 'target already configured'; end if;
         perform wk_defaults.provision(tenant_id,user_id) from tenant_members
          where tenant_id={t} and role='owner' and status='active' and deleted_at is null;
         if not exists(select 1 from wk_defaults.spaces where tenant_id={t})
          then raise exception 'target has no active owner'; end if;
        end $$;""")
    if args.mode == "check":
        statements.append("rollback;")
    sql("\n".join(statements), True)
    print(args.mode, "OK", len(targets), "existing targets")


if __name__ == "__main__":
    main()
