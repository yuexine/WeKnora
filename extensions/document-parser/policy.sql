\set ON_ERROR_STOP on
BEGIN;
-- Runs as deployment operator, inside a transaction. Role has no write grants.
CREATE SCHEMA wk_mineru;
REVOKE ALL ON SCHEMA wk_mineru FROM PUBLIC;
CREATE TABLE wk_mineru.policy(
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL DEFAULT 1,
 tier text NOT NULL CHECK(tier IN ('basic','flash','standard')),
 method text NOT NULL CHECK(method IN ('auto','ocr','txt')),
 changed timestamptz NOT NULL DEFAULT now()
);
INSERT INTO wk_mineru.policy(tier,method) VALUES (:'tier',:'method');
CREATE TABLE wk_mineru.bindings(
 tenant_id bigint PRIMARY KEY,
 mode text NOT NULL CHECK(mode IN ('follow','pinned','private')),
 revision bigint NOT NULL, digest text UNIQUE,
 changed timestamptz NOT NULL DEFAULT now(),
 CHECK((mode='private')=(digest IS NULL))
);
CREATE TABLE wk_mineru.route(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), origin text NOT NULL CHECK(origin ~ '^https?://[A-Za-z0-9.-]+:[0-9]+$'));
INSERT INTO wk_mineru.route(origin) VALUES (:'endpoint');
CREATE FUNCTION wk_mineru.endpoint() RETURNS text LANGUAGE sql STABLE AS
$$ SELECT origin FROM wk_mineru.route $$;
CREATE FUNCTION wk_mineru.fp(keytext text) RETURNS text LANGUAGE sql IMMUTABLE STRICT AS
$$ SELECT encode(sha256(convert_to(keytext,'UTF8')),'hex') $$;
-- The only object the relay can SELECT. Never return a raw key or workspace metadata.
CREATE VIEW wk_mineru.active WITH (security_barrier=true) AS
 SELECT b.digest FROM wk_mineru.bindings b JOIN public.tenants t ON t.id=b.tenant_id
 WHERE t.status='active' AND t.deleted_at IS NULL AND b.mode IN ('follow','pinned')
 AND t.parser_engine_config->>'mineru_endpoint'=(SELECT origin FROM wk_mineru.route)
 AND b.digest=encode(sha256(convert_to(t.parser_engine_config->>'mineru_server_api_key','UTF8')),'hex');
CREATE FUNCTION wk_mineru.settings(c jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
$$ SELECT jsonb_build_array(coalesce(c->>'mineru_tier',''),
 coalesce(c->>'mineru_parse_method',case when c->>'mineru_enable_ocr'='false' then 'txt' else 'auto' end)) $$;
-- Own only the self-hosted route, local credential, tier and PDF mode.
-- All other parser fields, including cloud, PaddleOCR and legacy options, pass through.
CREATE FUNCTION wk_mineru.apply_config() RETURNS trigger LANGUAGE plpgsql
 SET search_path=pg_catalog,wk_mineru AS $$
DECLARE
 p policy%rowtype; b bindings%rowtype; c jsonb:=coalesce(nullif(NEW.parser_engine_config,'null'::jsonb),'{}');
 ep text:=coalesce(c->>'mineru_endpoint',''); k text:=coalesce(c->>'mineru_server_api_key','');
 kind text; d text; rev bigint; fresh boolean;
BEGIN
 IF NEW.deleted_at IS NOT NULL THEN RETURN NEW; END IF;
 SELECT * INTO b FROM bindings WHERE tenant_id=NEW.id;
 fresh:=NOT FOUND;
 IF fresh OR (TG_OP='UPDATE' AND OLD.deleted_at IS NOT NULL) THEN
  SELECT * INTO STRICT p FROM policy FOR SHARE;
 ELSE
  SELECT * INTO STRICT p FROM policy;
 END IF;
 rev:=p.revision;
 IF fresh THEN
  IF ep<>'' OR k<>'' OR coalesce(c->>'mineru_tier','')<>''
   OR coalesce(c->>'mineru_parse_method','auto')<>'auto'
   OR c->>'mineru_enable_ocr'='false' OR coalesce(c->>'mineru_vlm_server_url','')<>''
   OR coalesce(c->>'mineru_model','pipeline')<>'pipeline' OR coalesce(c->>'mineru_effort','')<>'' THEN
   kind:='private';
  ELSE
   kind:='follow';
  END IF;
 ELSIF b.mode='private' THEN
  kind:='private';rev:=b.revision;
 ELSIF ep<>endpoint() OR k='' OR fp(k) IS DISTINCT FROM b.digest THEN
  -- An endpoint change can carry the previous masked key. Never retain it.
  kind:='private';rev:=b.revision;
  IF fp(k)=b.digest THEN c:=c-'mineru_server_api_key'; END IF;
 ELSIF b.mode='pinned' OR settings(c) IS DISTINCT FROM settings(OLD.parser_engine_config) THEN
  kind:='pinned';rev:=b.revision;
 ELSE
  kind:='follow';
 END IF;
 IF kind='private' THEN
  IF k ~ '^wkm_[0-9a-f]{64}$' THEN c:=c-'mineru_server_api_key'; END IF;
  IF c IS DISTINCT FROM coalesce(nullif(NEW.parser_engine_config,'null'::jsonb),'{}') THEN NEW.parser_engine_config:=c; END IF;
 ELSE
  IF fresh THEN
   k:='wkm_'||replace(gen_random_uuid()::text||gen_random_uuid()::text,'-','');
   c:=c||jsonb_build_object('mineru_endpoint',endpoint(),'mineru_server_api_key',k);
  END IF;
  d:=fp(k);
  IF kind='follow' THEN
   c:=c||jsonb_build_object('mineru_tier',p.tier,'mineru_parse_method',p.method,'mineru_enable_ocr',p.method<>'txt');
  END IF;
  NEW.parser_engine_config:=c;
 END IF;
 IF fresh THEN INSERT INTO bindings(tenant_id,mode,revision,digest) VALUES(NEW.id,kind,rev,d);
 ELSIF (b.mode,b.revision,b.digest) IS DISTINCT FROM (kind,rev,d) THEN
  UPDATE bindings SET mode=kind,revision=rev,digest=d,changed=clock_timestamp() WHERE tenant_id=NEW.id;
 END IF;
 RETURN NEW;
END $$;
CREATE FUNCTION wk_mineru.bump() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (OLD.tier,OLD.method) IS NOT DISTINCT FROM (NEW.tier,NEW.method) THEN RETURN NULL; END IF;
 NEW.revision:=OLD.revision+1; NEW.changed:=clock_timestamp(); RETURN NEW;
END $$;
CREATE FUNCTION wk_mineru.propagate() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 -- Fire the BEFORE trigger with the actual locked row. Do not replace a JSON snapshot taken earlier.
 UPDATE public.tenants t SET parser_engine_config=t.parser_engine_config,updated_at=clock_timestamp()
 FROM wk_mineru.bindings b WHERE b.tenant_id=t.id AND t.deleted_at IS NULL AND b.mode='follow'
 AND b.revision<>NEW.revision;
 RETURN NEW;
END $$;
CREATE FUNCTION wk_mineru.forget() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN DELETE FROM wk_mineru.bindings WHERE tenant_id=OLD.id; RETURN OLD; END $$;
CREATE TRIGGER mineru_revision BEFORE UPDATE ON wk_mineru.policy FOR EACH ROW EXECUTE FUNCTION wk_mineru.bump();
CREATE TRIGGER mineru_propagate AFTER UPDATE ON wk_mineru.policy FOR EACH ROW EXECUTE FUNCTION wk_mineru.propagate();
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA wk_mineru FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA wk_mineru FROM PUBLIC;
CREATE TRIGGER wk_mineru_apply BEFORE INSERT OR UPDATE OF parser_engine_config,deleted_at ON public.tenants
 FOR EACH ROW EXECUTE FUNCTION wk_mineru.apply_config();
CREATE TRIGGER wk_mineru_delete AFTER DELETE ON public.tenants FOR EACH ROW EXECUTE FUNCTION wk_mineru.forget();

GRANT USAGE ON SCHEMA wk_mineru TO :"relay";
GRANT SELECT ON wk_mineru.active TO :"relay";

COMMIT;
