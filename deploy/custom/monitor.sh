#!/usr/bin/env bash
set -euo pipefail
: "${COMPOSE_PROJECT_NAME:?}" "${WK_EXPECTED_SERVICES:?}"
for svc in $WK_EXPECTED_SERVICES; do
  id=$(docker ps -q --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" --filter "label=com.docker.compose.service=$svc")
  if [[ -z $id ]]; then echo "Missing service $svc"; exit 1; fi
  state=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$id")
  if [[ $state != running && $state != healthy ]]; then
    echo "Service unavailable $svc" >&2
    exit 1
  fi
done
if [[ ${WK_CHECK_SKILLS:-false} == true ]]; then
  count=$(psql -XqAt -v ON_ERROR_STOP=1 -c "select count(*) from wk_defaults.spaces s join tenants t on t.id=s.tenant_id where t.deleted_at is null and t.status='active' and
    ((s.skill_state='pending' and s.provisioned<now()-interval '5 minutes') or
    (s.skill_state='ready' and exists(select from jsonb_each_text(s.bundle_handles) k,
      jsonb_each_text(s.boxmap) b where not exists(select from tenant_skills i where i.tenant_id=t.id and i.name=k.key and i.sandbox_config_id=b.value and i.status='ready' and i.enabled and i.deleted_at is null))))")
  [[ $count == 0 ]] || { echo "Review $count workspace skill sets"; exit 1; }
fi
