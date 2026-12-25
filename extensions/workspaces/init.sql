CREATE SCHEMA wk_defaults;
REVOKE ALL ON SCHEMA wk_defaults FROM PUBLIC;
CREATE TABLE wk_defaults.seed(revision integer primary key, cfg jsonb not null);
CREATE TABLE wk_defaults.spaces(
 tenant_id bigint primary key, revision int not null, boxmap jsonb NOT NULL, provider_id text NOT NULL, reader_id text NOT NULL, agent_ids jsonb NOT NULL,
 provisioned timestamptz NOT NULL DEFAULT now(), skill_state text NOT NULL DEFAULT 'pending', installed timestamptz, bundle_handles jsonb);
CREATE FUNCTION wk_defaults.provision(tid bigint, memberid text)
RETURNS void LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,public AS $$
DECLARE
 pdf text; d jsonb; a jsonb; cfg jsonb; b jsonb; bid text; aid text; oldbox text;
 boxes jsonb := '{}'; agents jsonb := '[]';
 wid text := gen_random_uuid()::text; gid text := gen_random_uuid()::text;
BEGIN
 IF tid<=0 THEN RETURN; END IF;
 PERFORM pg_advisory_xact_lock(618117,tid::integer);
 IF EXISTS(SELECT 1 FROM wk_defaults.spaces WHERE tenant_id=tid) THEN RETURN; END IF;
 IF NOT EXISTS(SELECT 1 FROM tenants t JOIN tenant_members m ON m.tenant_id=t.id
  WHERE t.id=tid AND t.deleted_at IS NULL AND m.user_id=memberid AND m.role='owner' AND m.status='active' AND m.deleted_at IS NULL) THEN RETURN; END IF;
 SELECT cfg0.cfg INTO STRICT d FROM wk_defaults.seed cfg0 WHERE revision=1;
 IF tid=(d->>'source_id')::bigint THEN RETURN; END IF;
 -- A later owner change must not reset a workspace that predates this add-on.
 IF EXISTS(SELECT 1 FROM tenants WHERE id=tid AND
    (coalesce(default_settings,'{}')<>'{}' OR EXISTS (
      SELECT 1 FROM jsonb_each(coalesce(nullif(parser_engine_config,'null'),'{}')) x
      WHERE x.value NOT IN ('null','""','[]') AND x.key<>'chat_parser_engine_rules'
        AND NOT (x.key=ANY(ARRAY['mineru_server_api_key','mineru_endpoint','mineru_parse_method','mineru_tier','mineru_enable_ocr'])
          AND coalesce(parser_engine_config->>'mineru_server_api_key','') ~ '^wkm_[0-9a-f]{64}$')
    )))
    OR EXISTS(SELECT 1 FROM custom_agents WHERE tenant_id=tid)
    OR EXISTS(SELECT 1 FROM tenant_sandbox_configs WHERE tenant_id=tid)
    OR EXISTS(SELECT 1 FROM web_search_providers WHERE tenant_id=tid)
    OR EXISTS(SELECT 1 FROM mcp_services WHERE tenant_id=tid)
 THEN RETURN; END IF;
 IF EXISTS(SELECT 1 FROM jsonb_each_text(d->'defaults') p WHERE NOT EXISTS
  (SELECT 1 FROM models WHERE id=p.value AND is_builtin AND status='active' AND deleted_at IS NULL))
 THEN RAISE EXCEPTION 'template models unavailable'; END IF;
 UPDATE tenants SET default_settings=coalesce(default_settings,'{}')||(d->'defaults'),
  parser_engine_config=coalesce(nullif(parser_engine_config,'null'),'{}')||(d->'parser'),updated_at=now()
  WHERE id=tid AND deleted_at IS NULL;
 IF EXISTS(SELECT 1 FROM web_search_providers WHERE tenant_id=tid AND is_default AND deleted_at IS NULL) THEN RAISE EXCEPTION 'preexisting search provider';END IF;
 -- copy only the encrypted credential of the approved Baidu provider.
 -- Each workspace owns its provider ID. No secrets in the template or SQL files.
 INSERT INTO web_search_providers(id,tenant_id,name,provider,description,parameters,is_default,created_at,updated_at)
 SELECT wid,tid,'百度搜索','baidu','',jsonb_build_object('api_key',w.parameters->>'api_key'),true,now(),now()
 FROM public.web_search_providers w
 JOIN public.tenants t ON t.id=w.tenant_id AND t.deleted_at IS NULL AND t.status='active'
 WHERE coalesce(d->>'baidu_id','')<>'' AND w.tenant_id=(d->>'source_id')::bigint AND w.id=d->>'baidu_id'
   AND w.provider='baidu' AND w.deleted_at IS NULL
   AND w.parameters->>'api_key' LIKE 'enc:v1:_%'
   AND EXISTS (SELECT 1 FROM public.tenant_members m JOIN public.users u ON u.id=m.user_id
     WHERE m.tenant_id=w.tenant_id AND m.role='owner' AND m.status='active' AND m.deleted_at IS NULL
       AND u.is_system_admin AND u.is_active AND u.deleted_at IS NULL);
 IF NOT FOUND THEN
  -- Keep search and the rest of provisioning usable if the source is removed.
  INSERT INTO web_search_providers(id,tenant_id,name,provider,description,parameters,is_default,created_at,updated_at)
  VALUES(wid,tid,d#>>'{web,name}','searxng',d#>>'{web,description}',d#>'{web,parameters}',true,now(),now());
 END IF;
 INSERT INTO mcp_services(id,tenant_id,name,description,enabled,transport_type,url,advanced_config,is_builtin,usage_instructions,created_at,updated_at)
 VALUES(gid,tid,'GitHub',d#>>'{reader,description}',true,'http-streamable',d#>>'{reader,url}',d#>'{reader,advanced_config}',false,d#>>'{reader,usage_instructions}',now(),now());
 FOR b IN SELECT value FROM jsonb_array_elements(d->'boxes') LOOP
  bid:=gen_random_uuid()::text;
  INSERT INTO tenant_sandbox_configs(id,tenant_id,name,description,sandbox_type,config,created_at,updated_at)
  VALUES(bid,tid,b->>'name',b->>'description','docker',b->'config',now(),now());
  boxes:=boxes||jsonb_build_object(b->>'id',bid);
 END LOOP;
 SELECT r->>'engine' INTO pdf FROM tenants t, jsonb_array_elements(nullif(t.parser_engine_config->'chat_parser_engine_rules','null')) r,
   jsonb_array_elements_text(r->'file_types') ft WHERE t.id=tid AND lower(trim(both '.' from trim(ft)))='pdf' LIMIT 1;
 FOR a IN SELECT value FROM jsonb_array_elements(d->'agents') LOOP
  aid:=CASE WHEN (a->>'is_builtin')::boolean THEN a->>'id' ELSE gen_random_uuid()::text END;
  cfg:=a->'config';
  -- SQL templates bypass the application create hook. Inherit missing PDF only.
  IF coalesce(pdf,'')<>'' AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(coalesce(nullif(cfg->'chat_parser_engine_rules','null'),'[]')) r,
      jsonb_array_elements_text(r->'file_types') ft WHERE lower(trim(both '.' from trim(ft)))='pdf') THEN
   cfg:=cfg || jsonb_build_object('chat_parser_engine_rules',
     coalesce(nullif(cfg->'chat_parser_engine_rules','null'),'[]') || jsonb_build_array(jsonb_build_object('file_types',jsonb_build_array('pdf'),'engine',pdf)));
  END IF;
  oldbox:=cfg->>'sandbox_config_id';
  IF coalesce(oldbox,'')<>'' THEN
   IF NOT boxes ? oldbox THEN RAISE EXCEPTION 'unmapped sandbox'; END IF;
   cfg:=cfg||jsonb_build_object('sandbox_config_id',boxes->>oldbox);
  END IF;
  IF coalesce(cfg->>'web_search_provider_id','')<>'' THEN cfg:=cfg||jsonb_build_object('web_search_provider_id',wid); END IF;
  IF jsonb_array_length(coalesce(nullif(cfg->'mcp_services','null'::jsonb),'[]'::jsonb))>0 THEN
    cfg:=cfg||jsonb_build_object('mcp_services',jsonb_build_array(gid));
  END IF;
  INSERT INTO custom_agents(id,name,description,avatar,is_builtin,tenant_id,created_by,config,created_at,updated_at,runnable_by_viewer)
  VALUES(aid,a->>'name',a->>'description',a->>'avatar',(a->>'is_builtin')::boolean,tid,
    CASE WHEN (a->>'is_builtin')::boolean THEN '' ELSE memberid END,cfg,now(),now(),(a->>'runnable_by_viewer')::boolean)
  ON CONFLICT (id,tenant_id) DO NOTHING;
  IF NOT FOUND THEN RAISE EXCEPTION 'conflict on preset'; END IF;
  agents:=agents||jsonb_build_array(aid);
 END LOOP;
 INSERT INTO wk_defaults.spaces(tenant_id,revision,boxmap,provider_id,reader_id,agent_ids,skill_state)
 VALUES(tid,1,boxes,wid,gid,agents,CASE WHEN d->>'skill_hash' IS NULL THEN 'disabled' ELSE 'pending' END);
END $$;
CREATE FUNCTION wk_defaults.on_owner()
RETURNS trigger LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,public AS $$
BEGIN
 -- No other account receives membership or grants. Only the first owner initializes a workspace.
 PERFORM wk_defaults.provision(NEW.tenant_id,NEW.user_id);
 RETURN NEW;
EXCEPTION WHEN OTHERS THEN
 -- Never block a registration if deployment dependencies are temporarily missing.
 RAISE WARNING 'workspace defaults pending for workspace % (%)',NEW.tenant_id,SQLSTATE;
 RETURN NEW;
END $$;
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA wk_defaults FROM PUBLIC;
CREATE TRIGGER wk_default_owner AFTER INSERT OR UPDATE OF role,status ON tenant_members
 FOR EACH ROW WHEN (NEW.role='owner' AND NEW.status='active' AND NEW.deleted_at IS NULL)
 EXECUTE FUNCTION wk_defaults.on_owner();
