#!/usr/bin/env bash
# Checks that the image starts as Velrod runs it, with a certificate only root and its group can read and no way to gain
# privileges, and makes its extensions in the database apps use: test.sh IMAGE
set -euo pipefail

image=$1
name=velrod-postgres-test-$$
certificates=$(mktemp -d)
chmod 755 "$certificates"
cleanup() {
  docker rm --force --volumes "$name" >/dev/null 2>&1 || true
  docker run --rm --volume "$certificates:/certificates" --entrypoint sh "$image" -c 'rm -f /certificates/*' || true
  rmdir "$certificates"
}
trap cleanup EXIT

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=postgres \
  -keyout "$certificates/tls.key" -out "$certificates/tls.crt" 2>/dev/null
docker run --rm --volume "$certificates:/certificates" --entrypoint sh "$image" -c 'chown 0:999 /certificates/* && chmod 440 /certificates/*'
docker run --detach --name "$name" --security-opt no-new-privileges --volume "$certificates:/etc/velrod/tls:ro" \
  --env POSTGRES_PASSWORD=test --env POSTGRES_DB=app --env PGDATA=/var/lib/postgresql/pgdata "$image" \
  postgres -c ssl=on -c ssl_cert_file=/etc/velrod/tls/tls.crt -c ssl_key_file=/etc/velrod/tls/tls.key \
  -c shared_preload_libraries=pg_stat_statements,pg_cron -c cron.database_name=app >/dev/null

query() { docker exec --env PGPASSWORD=test "$name" psql "host=127.0.0.1 user=postgres dbname=app sslmode=require" --set ON_ERROR_STOP=1 -Atqc "$1"; }
for _ in $(seq 180); do
  if query 'SELECT 1' >/dev/null 2>&1; then ready=1; break; fi
  sleep 0.5
done
if [ -z "${ready:-}" ]; then docker logs "$name" >&2; exit 1; fi

query 'CREATE EXTENSION vector; CREATE EXTENSION postgis; CREATE EXTENSION pg_cron; CREATE EXTENSION pg_stat_statements'
[ "$(query "SELECT '[1,2]'::vector <-> '[1,5]'::vector")" = 3 ]
[ "$(query 'SELECT ST_AsText(ST_Point(1, 2))')" = 'POINT(1 2)' ]
query "SELECT cron.schedule('nightly', '0 3 * * *', 'SELECT 1')" >/dev/null
query 'SHOW server_version'
