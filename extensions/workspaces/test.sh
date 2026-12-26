#!/bin/sh
# Always use a new, network-isolated, disposable PostgreSQL cluster.
set -eu
cd "$(dirname "$0")"
export WK_STATE="$(mktemp -d)" WK_SOURCE_SPACE=1 PGUSER=weknora PGDATABASE=weknora
unset WK_SKILL_SHA256 WK_SKILLS_JSON WK_AGENT_NAMES
export WK_BAIDU_PROVIDER_ID=provider
WK_DB_CONTAINER="$(docker run --rm -d --pull never --network none \
    --tmpfs /var/lib/postgresql:rw,nosuid,nodev,size=256m \
    -e POSTGRES_USER=weknora -e POSTGRES_HOST_AUTH_METHOD=trust postgres:18-alpine)"
export WK_DB_CONTAINER
trap 'docker stop -t 3 "$WK_DB_CONTAINER" >/dev/null; python3 -c "from pathlib import Path;import os; p=Path(os.environ[\"WK_STATE\"]); [(p/n).unlink(missing_ok=True) for n in [\"seed.json\",\"run.lock\"]];p.rmdir()"' EXIT
i=0
until docker exec "$WK_DB_CONTAINER" pg_isready -h 127.0.0.1 -U weknora >/dev/null; do
  i=$((i+1))
  [ "$i" -lt 35 ] || exit 1
  sleep 1
done
query() {
  docker exec -i "$WK_DB_CONTAINER" psql -XqAt -v ON_ERROR_STOP=1 -U weknora -d weknora
}
query <<'SQL'
CREATE TABLE tenants(id bigint primary key, default_settings jsonb, parser_engine_config jsonb, updated_at timestamptz, deleted_at timestamptz);
ALTER TABLE tenants ADD COLUMN status text DEFAULT 'active';
CREATE TABLE users(id text,is_system_admin boolean,is_active boolean,deleted_at timestamptz);
INSERT INTO users VALUES('source',true,true);
CREATE TABLE tenant_members(tenant_id bigint, user_id text, role text, status text, deleted_at timestamptz);
CREATE TABLE models(id text, is_builtin boolean, status text, deleted_at timestamptz);
CREATE TABLE web_search_providers(id text primary key,tenant_id bigint,name text,provider text,description text,parameters jsonb,is_default boolean,created_at timestamptz,updated_at timestamptz,deleted_at timestamptz);
CREATE TABLE mcp_services(id text primary key,tenant_id bigint,name text,description text,enabled boolean,transport_type text,url text,advanced_config jsonb,is_builtin boolean,usage_instructions text,created_at timestamptz,updated_at timestamptz,deleted_at timestamptz,headers jsonb,auth_config jsonb,env_vars jsonb);
CREATE TABLE tenant_sandbox_configs(id text primary key,tenant_id bigint,name text,description text,sandbox_type text,config jsonb,created_at timestamptz,updated_at timestamptz,deleted_at timestamptz,cordoned_at timestamptz);
CREATE TABLE custom_agents(id text,name text,description text,avatar text,is_builtin boolean,tenant_id bigint,created_by text,config jsonb,created_at timestamptz,updated_at timestamptz,runnable_by_viewer boolean,deleted_at timestamptz,primary key(id,tenant_id));
INSERT INTO tenants(id,default_settings,parser_engine_config) VALUES(1,
 '{"chat_model_id":"auto","utility_model_id":"auto","embedding_model_id":"emb","rerank_model_id":"rank","vlm_model_id":"vl","asr_model_id":"asr"}',
 '{"paddleocr_vl_endpoint":"https://ocr.example.org"}');
INSERT INTO models SELECT unnest(array['auto','emb','rank','vl','asr']),true,'active',null;
INSERT INTO tenants(id) values(2),(3),(4);
INSERT INTO tenant_members values(1,'source','owner','active'),(2,'existing','owner','active');
INSERT INTO web_search_providers VALUES('w',1,'web','searxng','','{"base_url":"https://search.example.org"}',true);
INSERT INTO web_search_providers VALUES('provider',1,'search','baidu','','{"api_key":"enc:v1:fixture","private":"ignore"}',false);
INSERT INTO tenant_sandbox_configs SELECT 'b'||n,1,'Box','','docker',
 jsonb_build_object('sandbox_type','docker','allocation_mode','session','docker',jsonb_build_object('image','example/template-'||n,'network_mode','none'),'skill_image','do-not-copy')
 FROM generate_series(1,4) n;
INSERT INTO custom_agents SELECT a,a,'','',a like 'builtin-%',1,'source',
 '{"model_id":"auto","sandbox_config_id":"b1","web_search_provider_id":"w","mcp_selection_mode":"selected","mcp_services":["source-only"]}'::jsonb,now(),now(),false
 FROM unnest(array['builtin-quick-answer','builtin-smart-reasoning','builtin-wiki-researcher','builtin-data-analyst','builtin-skill-installer','知识研究助手','Python 代码助手']) a;
SQL
digest=$(python3 -B install.py prepare | awk '{print $NF}')
python3 -B install.py check --digest "$digest" --target 2
python3 -B install.py apply --digest "$digest" --target 2
query <<'SQL'
UPDATE users SET is_system_admin=false;
INSERT INTO tenants(id,default_settings) VALUES (5,'{"chat_model_id":"custom"}');
INSERT INTO tenant_members VALUES(5,'changed','owner','active');
INSERT INTO tenant_members values(3,'new','owner','active'),(4,'viewer','viewer','active');
UPDATE custom_agents SET deleted_at=now() WHERE tenant_id=3 AND name='Python 代码助手';
UPDATE tenant_members SET status='active';
DO $$
BEGIN
 IF (SELECT count(*) FROM wk_defaults.spaces WHERE skill_state='disabled')<>2
 OR NOT EXISTS(SELECT 1 FROM web_search_providers WHERE tenant_id=2 AND provider='baidu' AND parameters='{"api_key":"enc:v1:fixture"}')
 OR NOT EXISTS(SELECT 1 FROM web_search_providers WHERE tenant_id=3 AND provider='searxng')
 OR EXISTS(SELECT 1 FROM mcp_services)
 OR EXISTS(SELECT 1 FROM wk_defaults.seed WHERE cfg::text LIKE '%source-only%')
 OR EXISTS(SELECT 1 FROM custom_agents WHERE tenant_id<>1 AND
    (config->>'mcp_selection_mode' IS DISTINCT FROM 'none' OR config->'mcp_services' IS DISTINCT FROM '[]'::jsonb))
 OR (SELECT count(*) FROM tenant_members)<>5
 OR (SELECT default_settings->>'chat_model_id' FROM tenants WHERE id=5)<>'custom'
 OR (SELECT count(*) FROM tenants WHERE id in (2,3) AND default_settings->>'chat_model_id'='auto')<>2
 OR (SELECT count(*) FROM tenant_sandbox_configs WHERE tenant_id<>1 AND NOT config ? 'skill_image')<>8
 OR (SELECT count(*) FROM custom_agents a JOIN tenant_sandbox_configs b ON b.tenant_id=a.tenant_id AND a.config->>'sandbox_config_id'=b.id
  JOIN web_search_providers w ON w.tenant_id=a.tenant_id AND a.config->>'web_search_provider_id'=w.id
  WHERE a.tenant_id in (2,3) AND a.deleted_at is null)<>13
 OR EXISTS(SELECT 1 FROM custom_agents WHERE tenant_id=4 OR (tenant_id<>1 AND created_by='source'))
 THEN RAISE EXCEPTION 'workspace isolation or idempotency mismatch'; END IF;
END $$;
SQL
echo "PASS: dry run, existing and new owner, local bindings, ignored viewer, preserved deletion"

# Smoke-test the upstream v0.9.1 -> main delta in the same disposable database.
# Only the columns referenced by migrations 138..147 are modeled here.
query <<'SQL'
CREATE TABLE agent_prompts (user_id VARCHAR(64), resolved_by VARCHAR(64));
CREATE TABLE task_pending_ops (id BIGINT PRIMARY KEY, dedup_key VARCHAR(128));
CREATE TABLE knowledge_processing_spans (knowledge_id VARCHAR(128), attempt INTEGER);
CREATE TABLE knowledges (id VARCHAR(128) PRIMARY KEY);
CREATE TABLE wiki_pages (id VARCHAR(36) PRIMARY KEY, knowledge_base_id VARCHAR(64),
  folder_id VARCHAR(64), deleted_at TIMESTAMPTZ);
INSERT INTO knowledge_processing_spans VALUES ('sample',1);
INSERT INTO task_pending_ops VALUES (1,'synthetic key');
INSERT INTO knowledges VALUES ('sample');
INSERT INTO wiki_pages(id,knowledge_base_id) VALUES ('p','k');
SQL
applied=0
for migration in ../../migrations/versioned/00013[89]_*.up.sql ../../migrations/versioned/00014[0-7]_*.up.sql; do
  query < "$migration"
  applied=$((applied+1))
done
[ "$applied" -eq 10 ]
query <<'SQL'
INSERT INTO tenants(id) VALUES (6);
INSERT INTO tenant_members VALUES (6,'post-migration','owner','active');
UPDATE knowledge_processing_spans SET attempt=2;
UPDATE task_pending_ops SET dedup_key=repeat('x', 512);
INSERT INTO wiki_ingest_map_steps VALUES (1,2,'sample','test');
INSERT INTO wiki_ingest_page_progress(pending_op_id,slug,applied) VALUES (1,'sample',true);
INSERT INTO wiki_page_contributions VALUES ('p','sample','note','[]');
UPDATE wiki_pages SET deleted_at=now() WHERE id='p';
DELETE FROM task_pending_ops WHERE id=1;
DO $$
BEGIN
 IF EXISTS(SELECT 1 FROM wiki_page_contributions)
 OR EXISTS(SELECT 1 FROM wiki_ingest_map_steps)
 OR EXISTS(SELECT 1 FROM wiki_ingest_page_progress)
 OR (SELECT count(*) FROM custom_agents WHERE tenant_id=6 AND deleted_at IS NULL)<>7
 OR (SELECT count(*) FROM wk_defaults.spaces WHERE tenant_id IN (2,3,6))<>3
 OR EXISTS(SELECT 1 FROM custom_agents WHERE tenant_id=3 AND name='Python 代码助手' AND deleted_at IS NULL)
 OR EXISTS(SELECT 1 FROM model_governance)
 OR EXISTS(SELECT 1 FROM session_secrets)
 THEN RAISE EXCEPTION 'post-migration invariant failed'; END IF;
END $$;
SQL
echo "PASS: ten upstream migrations, cleanup triggers, workspace provisioning after upgrade"

query <<'SQL'
CREATE ROLE test_relay;
SQL
{ echo '\set tier standard'; echo '\set method auto'; echo '\set endpoint http://wk-mineru:8876'; echo '\set relay test_relay'; cat ../document-parser/policy.sql; } | query
query <<'SQL'
INSERT INTO tenants(id,parser_engine_config) VALUES(7,'{"mineru_endpoint":"","mineru_api_key":"","chat_parser_engine_rules":[{"engine":"mineru","file_types":["pdf"]}]}'),(8,'{}'),(9,'{"mineru_endpoint":"https://private.invalid"}');
INSERT INTO tenant_members VALUES(7,'member','owner','active');
UPDATE tenants SET parser_engine_config=parser_engine_config||'{"mineru_tier":"basic"}'::jsonb WHERE id=8;
UPDATE wk_mineru.policy SET tier='flash';
DO $$
BEGIN
 IF (SELECT count(*) FROM wk_mineru.active)<>2
 OR (SELECT parser_engine_config->>'mineru_tier' FROM tenants WHERE id=7) IS DISTINCT FROM 'flash'
 OR (SELECT parser_engine_config->>'mineru_tier' FROM tenants WHERE id=8) IS DISTINCT FROM 'basic'
 OR (SELECT mode FROM wk_mineru.bindings WHERE tenant_id=9) IS DISTINCT FROM 'private'
 OR (SELECT count(*) FROM custom_agents WHERE tenant_id=7 AND config#>>'{chat_parser_engine_rules,0,engine}'='mineru')<>7
 THEN RAISE EXCEPTION 'parser inheritance failed'; END IF;
END $$;
SET ROLE test_relay;
SELECT count(*) FROM wk_mineru.active;
RESET ROLE;
UPDATE tenants SET status='inactive' WHERE id=7;
UPDATE tenants SET parser_engine_config=parser_engine_config||'{"mineru_endpoint":"https://private.invalid"}'::jsonb WHERE id=8;
DO $$
BEGIN
 IF EXISTS(SELECT FROM wk_mineru.active) OR (SELECT parser_engine_config ? 'mineru_server_api_key' FROM tenants WHERE id=8)
 THEN RAISE EXCEPTION 'revocation failed'; END IF;
END $$;
SQL
echo "PASS: policy, private overrides, workspace integration, authorization revocation"

# Only the container/file I/O of the worker is mocked. Run its transaction
# against the isolated PostgreSQL fixture and verify the resulting bindings.
query <<'SQL'
ALTER TABLE tenants ADD default_storage_backend_id text DEFAULT '11111111-1111-1111-1111-111111111111';
CREATE TABLE resources(id text primary key, handle text unique, tenant_id bigint, storage_backend_id text,provider text,physical_path text,location_hash text,kind text,mime_type text,original_name text,size int,content_hash text,lifecycle text,state text);
CREATE TABLE tenant_skill_catalog(id text primary key,tenant_id bigint,name text, version text,description text,instructions text,bundle_ref text,bundle_sha256 text,created_at timestamptz,updated_at timestamptz,deleted_at timestamptz);
CREATE TABLE tenant_skills(id text primary key,tenant_id bigint,sandbox_config_id text,name text,version text,description text,instructions text,bundle_ref text,bundle_sha256 text,enabled boolean,installed_snapshot_id text,status text,catalog_id text,deleted_at timestamptz);
CREATE TABLE tenant_skill_snapshots(id text primary key,tenant_id bigint,sandbox_config_id text,generation int,trigger text,state text,skill_id text,snapshot_id text,parent_snapshot_id text,planned_name text);
UPDATE wk_defaults.spaces SET skill_state='pending' WHERE tenant_id=7;
SQL
WK_DISPOSABLE_FIXTURE=1 python3 -B fixture_jobs.py
