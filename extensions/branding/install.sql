-- Run once as the deployment owner. The random role password is provided via stdin.
BEGIN;
SET LOCAL lock_timeout='3s';
SET LOCAL statement_timeout='10s';
CREATE ROLE wk_brand_api LOGIN NOINHERIT NOCREATEDB NOCREATEROLE NOSUPERUSER CONNECTION LIMIT 10 PASSWORD :'brand_password';
CREATE SCHEMA wk_brand;
REVOKE ALL ON SCHEMA wk_brand FROM PUBLIC;
CREATE FUNCTION wk_brand.read_settings()
RETURNS TABLE(k text, v text, changed timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
 SELECT key::text, value #>> '{}', updated_at FROM public.system_settings
 WHERE key IN ('branding.system_name','branding.logo','branding.logo_dark','branding.favicon')
$$;
CREATE FUNCTION wk_brand.set_value(k text,v text,actor text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
BEGIN
 IF k IS NULL OR k NOT IN ('branding.system_name','branding.logo','branding.logo_dark','branding.favicon')
    OR actor IS NULL OR actor !~ '^[a-f0-9-]{36}$'
    OR NOT EXISTS (SELECT 1 FROM public.users WHERE id=actor AND is_system_admin IS TRUE AND deleted_at IS NULL)
 THEN RAISE EXCEPTION 'not allowed'; END IF;
 IF v IS NULL THEN
   DELETE FROM public.system_settings WHERE key=k AND category='branding';
   RETURN;
 END IF;
 IF (k='branding.system_name' AND (length(v) NOT BETWEEN 1 AND 40 OR v ~ '[[:cntrl:]<>]'))
    OR (k<>'branding.system_name' AND v !~ '^[a-f0-9]{64}[.]png$')
 THEN RAISE EXCEPTION 'invalid brand value'; END IF;
 INSERT INTO public.system_settings(key,value,value_type,category,last_modified_by)
 VALUES(k,to_jsonb(v),'string','branding',actor)
 ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value,updated_at=clock_timestamp(),last_modified_by=actor
 WHERE public.system_settings.category='branding' AND public.system_settings.value IS DISTINCT FROM EXCLUDED.value;
END $$;
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA wk_brand FROM PUBLIC;
GRANT USAGE ON SCHEMA wk_brand TO wk_brand_api;
GRANT EXECUTE ON FUNCTION wk_brand.read_settings(),wk_brand.set_value(text,text,text) TO wk_brand_api;
COMMIT;
