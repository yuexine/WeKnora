#!/usr/bin/env bash
# Operator-provided paths only. No pruning or writes to source volumes.
set -euo pipefail
umask 077
: "${WK_BACKUP_DIR:?}" "${WK_FILES:?}" "${WK_DEPLOY_FILES:?}" "${WK_PASSPHRASE_FILE:?}" "${PGDATABASE:?}"
test "$(stat -c %a "$WK_PASSPHRASE_FILE")" = 600
test -s "$WK_PASSPHRASE_FILE"
for src in "$WK_FILES" "$WK_DEPLOY_FILES"; do
    test -d "$src"
    case "$(realpath "$WK_BACKUP_DIR")/" in "$(realpath "$src")/"*) exit 1;; esac
    case "$(realpath "$WK_PASSPHRASE_FILE")" in "$(realpath "$src")/"*) exit 1;; esac
done
exec 9>"$WK_BACKUP_DIR/.backup.lock"
flock -n 9
dest=$(mktemp -d "$WK_BACKUP_DIR/.partial-XXXXXXXX")
gpg_opts=(--batch --quiet --pinentry-mode loopback --passphrase-file "$WK_PASSPHRASE_FILE" --no-symkey-cache)
encrypt() { gpg "${gpg_opts[@]}" --symmetric --cipher-algo AES256 --output "$dest/$1.gpg"; }
decrypt() { gpg "${gpg_opts[@]}" --decrypt "$dest/$1.gpg"; }
pg_dump -Fc --lock-wait-timeout=3000 | encrypt database
decrypt database | pg_restore -f /dev/null
pg_dumpall --roles-only | encrypt roles
decrypt roles > /dev/null
tar -C "$WK_FILES" -cf - . | encrypt files
decrypt files | tar -tf - > /dev/null
snapshot() { python3 -IB "$(dirname "$0")/snapshot.py" "$1"; }
snapshot manifest | encrypt manifest
tar -C "$WK_DEPLOY_FILES" -cf - . | encrypt deploy
snapshot manifest | cmp - <(decrypt manifest)
decrypt deploy | tar -tf - > /dev/null
# Accept completed, consistent exports only, never a live database directory.
for kind in redis graph; do
    input=""
    if [[ $kind == redis ]]; then input=${WK_REDIS_EXPORT:-}; else input=${WK_GRAPH_EXPORT:-}; fi
    if [[ -n $input ]]; then
        test -f "$input" && test -s "$input" || exit 1
        encrypt "$kind" < "$input"
        decrypt "$kind" | cmp - "$input"
    elif [[ $kind == redis && ${WK_BACKUP_REDIS:-false} == true ]] || [[ $kind == graph && -n ${WK_GRAPH_HOST:-} ]]; then
        snapshot "$kind" | encrypt "$kind"
        decrypt "$kind" > /dev/null
    fi
done
(cd "$dest" && sha256sum ./*.gpg > SHA256SUMS && sha256sum -c SHA256SUMS)
mv -T "$dest" "$WK_BACKUP_DIR/$(date -u +%Y%m%d-%H%M%S)"
