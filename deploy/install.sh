#!/usr/bin/env bash
# Installs Velrod with Docker Compose, or upgrades the Velrod it finds. It's safe to run again: it keeps the settings and
# secrets in .env, backs the database up before a new image runs, and changes nothing if it fails before the switch.
#
#   curl -fsSL https://raw.githubusercontent.com/velrod-dev/velrod/main/deploy/install.sh | sudo bash
#
# Pass options after `bash -s --`, like `sudo bash -s -- --version 0.5.0`. --help lists them.

set -euo pipefail
shopt -s inherit_errexit

readonly REPO=velrod-dev/velrod
readonly SOURCE=https://github.com/velrod-dev/velrod
readonly IMAGE=ghcr.io/velrod-dev/velrod
readonly DEFAULT_DIR=/opt/velrod
readonly DEFAULT_PORT=8443
# The first release with sign-in and HTTPS on 8443, which this setup assumes
readonly MIN_VERSION=0.5.0
readonly KEEP_BACKUPS=3

stage="" backup="" created_dir=""

# On any exit: drops the staged files, and the install's directory when this run made it and never installed into it
cleanup() {
  [ -z "$stage" ] || rm -rf -- "$stage"
  if [ -n "$created_dir" ] && [ ! -e "$created_dir/.env" ]; then
    rmdir -- "$created_dir"
  fi
}

usage() {
  cat <<EOF
Installs Velrod on this server with Docker Compose, or upgrades the Velrod already here.

Usage: install.sh [options]

  --dir DIR          Where compose.yaml and .env go. Defaults to the directory of the Velrod already
                     here, or $DEFAULT_DIR.
  --version VERSION  A release, like $MIN_VERSION, or edge for the latest commit on main. Defaults to the
                     latest release, or to edge when that's what runs now. Never older than what runs now.
  --port PORT        The port to serve Velrod on, or an address and port, like 127.0.0.1:$DEFAULT_PORT.
                     Defaults to $DEFAULT_PORT.
  --hosts NAMES      Names you reach Velrod at besides its IP addresses, comma-separated, like velrod.lan.
  -y, --yes          Ask nothing: take the defaults for whatever isn't given.
  -h, --help         Show this help.

A new install asks for its port and names. Run this again to upgrade: it keeps your settings, and
--port and --hosts change them.
EOF
}

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
die() {
  printf '\nError: %s\n' "$*" >&2
  exit 1
}

# fetch URL FILE: downloads over HTTPS only
fetch() {
  curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --connect-timeout 10 -o "$2" "$1"
}

compose_url() {
  local ref=v$1
  [ "$1" != edge ] || ref=main
  printf 'https://raw.githubusercontent.com/%s/%s/deploy/compose.yaml' "$REPO" "$ref"
}

latest_release() {
  curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --connect-timeout 10 -H 'Accept: application/vnd.github+json' \
    "https://api.github.com/repos/$REPO/releases/latest" | grep -o '"tag_name": *"v[^"]*"' | sed 's/.*"v//; s/"$//'
}

is_release() { [[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; }

# older A B: whether release A comes before release B
older() {
  [ "$1" != "$2" ] || return 1
  if [ "${1%%-*}" = "${2%%-*}" ]; then
    # 1.2.0-rc.1 comes before 1.2.0, which sort -V puts first
    case $2 in *-*) ;; *) return 0 ;; esac
    case $1 in *-*) ;; *) return 1 ;; esac
  fi
  [ "$(printf '%s\n' "$1" "$2" | sort -V)" = "$(printf '%s\n' "$1" "$2")" ]
}

# env_get FILE KEY: KEY's value in a .env file, without quotes around it
env_get() {
  sed -n "s/^$2=//p" "$1" | tail -n 1 | sed -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'$/\1/"
}

# env_set FILE KEY VALUE: sets KEY in a .env file, on the line that has it or a new one
env_set() {
  local tmp
  tmp=$(mktemp "$1.XXXXXX")
  awk -v k="$2" -v v="$3" '
    index($0, k "=") == 1 { if (!done) print k "=" v; done = 1; next }
    { print }
    END { if (!done) print k "=" v }' "$1" >"$tmp"
  mv -f "$tmp" "$1"
}

valid_port() {
  if [[ $1 =~ ^(([0-9]{1,3}\.){3}[0-9]{1,3}:)?([0-9]{1,5})$ ]] && ((10#${BASH_REMATCH[3]} >= 1 && 10#${BASH_REMATCH[3]} <= 65535)); then
    return 0
  fi
  say "Give a port from 1 to 65535, or an IPv4 address and a port, like 127.0.0.1:$DEFAULT_PORT." >&2
  return 1
}

valid_hosts() {
  if [[ -z $1 || $1 =~ ^[A-Za-z0-9.-]+(,[A-Za-z0-9.-]+)*$ ]]; then
    return 0
  fi
  say "Give host names separated by commas, like velrod.lan,velrod.example.com." >&2
  return 1
}

# A terminal to ask on, even when this script comes in through a pipe
can_ask() { (: </dev/tty) 2>/dev/null; }

# ask PROMPT DEFAULT VALIDATOR: asks on the terminal until VALIDATOR takes the answer, and prints it
ask() {
  local answer
  while :; do
    printf '%s%s: ' "$1" "${2:+ [$2]}" >/dev/tty
    IFS= read -r answer </dev/tty || die "No answer to: $1"
    answer=${answer//[[:space:]]/}
    answer=${answer:-$2}
    if "$3" "$answer"; then
      printf '%s' "$answer"
      return 0
    fi
  done
}

# Compose with the new compose.yaml and .env before they replace the ones in place
compose_staged() {
  local files=(-f "$stage/compose.yaml")
  [ ! -f compose.override.yaml ] || files+=(-f compose.override.yaml)
  docker compose --project-directory . --env-file "$stage/.env" "${files[@]}" "$@"
}

# project_container PROJECT SERVICE: the ID of the service's container, running or not
project_container() {
  docker ps -aq --filter "label=com.docker.compose.project=$1" --filter "label=com.docker.compose.service=$2"
}

# The directories of the Velrod installs here, from the labels Compose and Velrod's image put on their containers
install_dirs() {
  docker ps -a --filter "label=org.opencontainers.image.source=$SOURCE" --filter label=com.docker.compose.service=api \
    --format '{{.Label "com.docker.compose.project.working_dir"}}' | sort -u
}

new_env() {
  local password key
  password=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
  key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
  cat <<EOF
# Velrod's settings, which compose.yaml beside it reads. Keep this file to yourself, and a copy of it somewhere safe:
# VELROD_ENCRYPTION_KEY encrypts the SSH key Velrod logs in to your servers with, and without it Velrod can't read it.
# The installer sets VELROD_VERSION on each upgrade, and the rest only when you pass it --port or --hosts.

# A release, like $MIN_VERSION, or edge for the latest commit on main
VELROD_VERSION=
# The port to serve Velrod on, or an address and port, like 127.0.0.1:$DEFAULT_PORT
VELROD_PORT=
# Names you reach Velrod at besides its IP addresses, comma-separated
VELROD_ALLOWED_HOSTS=
POSTGRES_PASSWORD=$password
VELROD_ENCRYPTION_KEY=$key
EOF
}

# backup_database PROJECT VERSION: dumps the database into backup, under backups/, keeping the newest few
backup_database() {
  local pg i dumps
  pg=$(project_container "$1" postgres)
  if [ -n "$pg" ]; then
    docker start "$pg" >/dev/null
  else
    compose_staged up -d --no-deps postgres
    pg=$(project_container "$1" postgres)
  fi
  for i in $(seq 60); do
    if docker exec "$pg" pg_isready -q 2>/dev/null; then
      break
    fi
    [ "$i" -lt 60 ] || die "Postgres didn't start, so the database couldn't be backed up. Nothing else has changed."
    sleep 1
  done
  mkdir -p -m 700 backups
  # Timestamps first, so names sort by age
  backup=backups/$(date -u +%Y%m%dT%H%M%SZ)-velrod-$2.dump
  (umask 077 && docker exec "$pg" sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' >"$backup.partial") ||
    die "Couldn't back the database up. Nothing else has changed."
  mv "$backup.partial" "$backup"
  dumps=(backups/*-velrod-*.dump)
  if [ "${#dumps[@]}" -gt "$KEEP_BACKUPS" ]; then
    rm -f -- "${dumps[@]:0:${#dumps[@]}-KEEP_BACKUPS}"
  fi
}

primary_ip() {
  command -v ip >/dev/null || return 0
  ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' || true
}

main() {
  local dir="" version="" port="" hosts="" hosts_given="" yes=""
  while [ $# -gt 0 ]; do
    case $1 in
      --dir | --version | --port | --hosts)
        [ $# -ge 2 ] || die "$1 needs a value."
        case $1 in
          --dir) dir=$2 ;;
          --version) version=${2#v} ;;
          --port) port=$2 ;;
          --hosts) hosts=${2//[[:space:]]/} hosts_given=1 ;;
        esac
        shift 2
        ;;
      -y | --yes) yes=1 && shift ;;
      -h | --help) usage && return 0 ;;
      *) die "Unknown option $1. See --help." ;;
    esac
  done
  [ -z "$port" ] || valid_port "$port" || exit 1
  [ -z "$hosts_given" ] || valid_hosts "$hosts" || exit 1

  [ "$(uname -s)" = Linux ] || die "Velrod's installer runs on Linux."
  local cmd
  for cmd in curl flock od base64 awk sed cmp; do
    command -v "$cmd" >/dev/null || die "This script needs $cmd. Install it, then run this again."
  done
  command -v docker >/dev/null ||
    die "Docker isn't installed. Install Docker Engine as https://docs.docker.com/engine/install/ shows, then run this again."
  docker compose version >/dev/null 2>&1 ||
    die "Docker Compose isn't installed. Install it as https://docs.docker.com/compose/install/linux/ shows, then run this again."
  docker info >/dev/null 2>&1 || die "Can't reach Docker. Check that it's running, and run this as root, like: sudo bash install.sh"

  if [ -z "$dir" ]; then
    local found
    mapfile -t found < <(install_dirs)
    case ${#found[@]} in
      0) dir=$DEFAULT_DIR ;;
      1) dir=${found[0]} ;;
      *) die "Velrod runs from more than one directory here (${found[*]}). Pick one with --dir." ;;
    esac
  fi
  local existed=""
  [ ! -e "$dir" ] || existed=1
  { mkdir -p -- "$dir" && cd -- "$dir" && [ -w . ]; } 2>/dev/null ||
    die "Can't write to $dir. Run this as root, like: sudo bash install.sh, or pick a directory with --dir."
  dir=$PWD
  [ -n "$existed" ] || created_dir=$dir
  trap cleanup EXIT
  exec 9<.
  flock -n 9 || die "Another run of this script is working in $dir. Wait for it to finish."

  local current=""
  [ ! -f .env ] || current=$(env_get .env VELROD_VERSION)
  if is_release "$current" && older "$current" "$MIN_VERSION"; then
    die "Velrod $current runs here. This script upgrades $MIN_VERSION and later: upgrade to $MIN_VERSION by hand first."
  fi
  if [ -z "$version" ]; then
    if [ "$current" = edge ]; then
      version=edge
    else
      version=$(latest_release) && [ -n "$version" ] || die "Couldn't find Velrod's latest release on GitHub. Name one with --version."
    fi
  fi
  if [ "$version" != edge ]; then
    is_release "$version" || die "$version isn't a release, like $MIN_VERSION, or edge."
    if older "$version" "$MIN_VERSION"; then
      die "This script installs Velrod $MIN_VERSION and later."
    fi
    if is_release "$current" && older "$version" "$current"; then
      die "Velrod $current runs here, which is newer than $version. It can't go back to an older release, whose database may differ."
    fi
  fi

  if [ ! -f .env ]; then
    if [ -z "$yes" ] && can_ask; then
      say "Setting Velrod up in $dir. Press Enter to take the default in brackets."
      [ -n "$port" ] || port=$(ask "Port to serve Velrod on, or an address and port" "$DEFAULT_PORT" valid_port)
      [ -n "$hosts_given" ] || hosts=$(ask "Names you'll reach it at besides its IP addresses, comma-separated (Enter for none)" "" valid_hosts)
    fi
    port=${port:-$DEFAULT_PORT} hosts_given=1
  fi

  stage=$(mktemp -d "$dir/.install.XXXXXX")
  step "Getting Velrod $version"
  fetch "$(compose_url "$version")" "$stage/compose.yaml" ||
    die "Couldn't download compose.yaml for Velrod $version. See its releases at $SOURCE/releases"
  # A compose.yaml unlike the new one must be the installed release's own, or upgrading would drop changes made to it
  if [ -f compose.yaml ] && ! cmp -s compose.yaml "$stage/compose.yaml"; then
    if [ -z "$current" ] || ! fetch "$(compose_url "$current")" "$stage/installed.yaml" || ! cmp -s compose.yaml "$stage/installed.yaml"; then
      die "$dir/compose.yaml has changes of your own, which upgrading would drop. Move them to compose.override.yaml beside it, which Compose reads too and upgrades leave alone, then delete compose.yaml and run this again."
    fi
  fi
  if [ -f .env ]; then
    cp .env "$stage/.env"
  else
    (umask 077 && new_env >"$stage/.env")
  fi
  env_set "$stage/.env" VELROD_VERSION "$version"
  [ -z "$port" ] || env_set "$stage/.env" VELROD_PORT "$port"
  [ -z "$hosts_given" ] || env_set "$stage/.env" VELROD_ALLOWED_HOSTS "$hosts"

  local config project elsewhere volumes
  config=$(compose_staged config) || die "Velrod $version's compose.yaml doesn't take these settings. Nothing has changed."
  project=$(sed -n '1s/^name: //p' <<<"$config")
  # Compose names the project after this directory, and a project of that name from another one isn't Velrod's to take
  mapfile -t elsewhere < <(docker ps -a --filter "label=com.docker.compose.project=$project" \
    --format '{{.Label "com.docker.compose.project.working_dir"}}' | grep -vxF -- "$dir" | sort -u)
  if [ "${#elsewhere[@]}" -gt 0 ]; then
    die "Docker already runs a Compose project named $project, from ${elsewhere[*]}, which Velrod in $dir would take over. Pick a directory with another name, like --dir /opt/velrod-server: Compose names the project after it."
  fi
  mapfile -t volumes < <(docker volume ls -q --filter "label=com.docker.compose.project=$project")
  if [ ! -f .env ] && [ "${#volumes[@]}" -gt 0 ]; then
    # Containers from this directory show the data is this install's; without them, it could be any project's
    if [ -n "$(docker ps -aq --filter "label=com.docker.compose.project=$project")" ]; then
      die "Docker has data from a Velrod in $dir (${volumes[*]}), but its .env is gone. Put that .env back from your copy and run this again. To start over and lose that data, remove it with: cd / && docker compose -p $project down -v"
    fi
    die "Docker has data of a Compose project named $project (${volumes[*]}), which Velrod in $dir would take over, and no .env here says it's Velrod's. If it is, put that .env back from your copy and run this again. If not, pick a directory with another name, like --dir /opt/velrod-server: Compose names the project after it."
  fi

  compose_staged pull || die "Couldn't pull Velrod's images. Nothing has changed."

  # Before a new image runs its migrations, unless the database is new or the running API has that image already
  local api
  api=$(project_container "$project" api)
  if [ "${#volumes[@]}" -gt 0 ] && { [ -z "$api" ] || [ "$(docker inspect -f '{{.Image}}' "$api")" != "$(docker image inspect -f '{{.Id}}' "$IMAGE:$version")" ]; }; then
    step "Backing the database up"
    backup_database "$project" "${current:-unknown}"
    say "Saved it to $dir/$backup"
  fi

  step "Starting Velrod $version"
  if [ -f .env ]; then
    chmod --reference=.env "$stage/.env"
    [ "$EUID" -ne 0 ] || chown --reference=.env "$stage/.env"
  fi
  chmod 644 "$stage/compose.yaml"
  mv -f "$stage/compose.yaml" compose.yaml
  mv -f "$stage/.env" .env
  local failed="Velrod $version didn't start. See why with: cd $dir && docker compose logs migrate api worker"
  [ -z "$backup" ] || failed+=". The database as it was before is in $dir/$backup"
  docker compose up -d --remove-orphans || die "$failed"

  local spec port_num bind local_host base i
  spec=$(env_get .env VELROD_PORT)
  spec=${spec:-$DEFAULT_PORT}
  port_num=${spec##*:}
  bind=${spec%"$port_num"}
  bind=${bind%:}
  case $bind in '' | 0.0.0.0 | '[::]') local_host=127.0.0.1 ;; *) local_host=$bind ;; esac
  base=https://$local_host:$port_num
  # Velrod's own certificate is self-signed, and this only asks whether it answers
  for i in $(seq 90); do
    if curl -ksf --max-time 3 -o /dev/null "$base/readyz" && [ -n "$(docker compose ps -q --status running worker)" ]; then
      break
    fi
    [ "$i" -lt 90 ] || die "$failed"
    sleep 2
  done

  local api_logs api_env fingerprint="" code="" first_admin names
  api=$(docker compose ps -q api)
  api_logs=$(docker logs --since "$(docker inspect -f '{{.State.StartedAt}}' "$api")" "$api" 2>&1)
  api_env=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$api")
  # Only Velrod's own certificate needs checking by hand: one of yours is set in the API's environment
  if ! grep -q '^VELROD_TLS_CERT_FILE=.' <<<"$api_env"; then
    fingerprint=$(sed -n 's/.*tls certificate ready.* fingerprint=\([0-9A-F:]*\).*/\1/p' <<<"$api_logs" | tail -n 1)
  fi
  first_admin=$(curl -ksf --max-time 3 "$base/api/v1/first-admin" || true)
  if [[ $first_admin =~ \"needed\":\ *true ]]; then
    code=$(sed -n 's/.*setup code.* code=\([A-Z0-9]*\).*/\1/p' <<<"$api_logs" | tail -n 1)
  fi

  if [ -z "$current" ]; then
    step "Velrod $version is running"
  elif [ "$current" != "$version" ]; then
    step "Velrod is upgraded from $current to $version"
  else
    step "Velrod $version is up to date"
  fi
  say "Open it at:"
  local address
  case $bind in
    '' | 0.0.0.0 | '[::]')
      address=$(primary_ip)
      [ -n "$address" ] || address="<this server's address>"
      ;;
    *) address=$bind ;;
  esac
  IFS=, read -ra names <<<"$(env_get .env VELROD_ALLOWED_HOSTS)"
  for i in "$address" "${names[@]}"; do
    say "  https://$i:$port_num"
  done
  if [ "$local_host" = 127.0.0.1 ] && [ -n "$bind" ]; then
    say "It listens on this server alone: reach it through an SSH tunnel, like: ssh -N -L $port_num:127.0.0.1:$port_num you@this-server"
  fi
  if [ -n "$fingerprint" ]; then
    say "Your browser warns about Velrod's own certificate once. Check that it shows this SHA-256 fingerprint before going on:"
    say "  $fingerprint"
  fi
  [ -z "$code" ] || say "Create the first account, an admin, with this setup code: $code"
  if [ -z "$current" ]; then
    say ""
    say "Keep a copy of $dir/.env somewhere safe: Velrod can't read its SSH key without the encryption key in it."
    say "An account can run commands as root on the servers you add, so keep port $port_num where only your people reach it."
  fi
  say ""
  say "Manage it from $dir with docker compose, like: docker compose logs -f api"
  say "Put changes of your own in compose.override.yaml there: upgrades replace compose.yaml. To upgrade, run this again."
}

main "$@"
