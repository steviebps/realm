#!/usr/bin/env bash
# Runs a command with a PostgreSQL and an etcd for the tests that need one,
# which skip without their variables (REALM_POSTGRES_TEST_URL,
# REALM_ETCD_TEST_ENDPOINTS):
#
#   ./scripts/backends.sh go test -race -count=1 ./pkg/storage/... ./http/... ./webhooks/...
#
# A backend whose variable is already set is used as it is. For each other,
# this starts a throwaway server in a temporary directory, sets the variable,
# and stops and removes it when the command ends. It fails, and runs nothing,
# when it cannot start one: a run that skipped a backend would pass having
# tested nothing of it.
#
# PostgreSQL is the one installed here (initdb and pg_ctl); this says so
# when CI's postgres job runs another major version. etcd is the release
# CI's etcd job runs, downloaded once into .bin/.
set -euo pipefail

[ $# -gt 0 ] || {
  echo "usage: $0 command [args...]" >&2
  exit 2
}

root=$(cd "$(dirname "$0")/.." && pwd)
ci="$root/.github/workflows/ci.yml"
pg_port=${REALM_BACKENDS_POSTGRES_PORT:-15432}
etcd_port=${REALM_BACKENDS_ETCD_PORT:-12379}
work=$(mktemp -d)
# PostgreSQL runs as another user when this runs as root
chmod 755 "$work"
pg_data=
etcd_pid=
cmd_pid=

fail() {
  echo "backends: $*" >&2
  exit 1
}

# initdb and pg_ctl refuse to run as root, as a cloud session does.
as_postgres() {
  if [ "$(id -u)" = 0 ]; then
    runuser -u postgres -- "$@"
  else
    "$@"
  fi
}

cleanup() {
  [ -n "$cmd_pid" ] && kill "$cmd_pid" 2>/dev/null && wait "$cmd_pid" 2>/dev/null || true
  # waited for, so that it writes nothing more into the directory removed below
  [ -n "$etcd_pid" ] && kill "$etcd_pid" 2>/dev/null && wait "$etcd_pid" 2>/dev/null || true
  [ -n "$pg_data" ] && as_postgres "$pg_bin/pg_ctl" -D "$pg_data" -m immediate -w stop >/dev/null 2>&1 || true
  # the command's status is the script's, whatever is left to remove
  rm -rf "$work" || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Prints the directory of initdb and pg_ctl: Debian keeps them off PATH.
find_pg_bin() {
  local dir
  if command -v pg_ctl >/dev/null && command -v initdb >/dev/null; then
    dirname "$(command -v pg_ctl)"
    return
  fi
  for dir in $(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -t/ -k5 -n -r); do
    [ -x "$dir/initdb" ] && echo "$dir" && return
  done
  return 1
}

start_postgres() {
  pg_bin=$(find_pg_bin) || fail "no PostgreSQL here (initdb and pg_ctl): install one, or set REALM_POSTGRES_TEST_URL to a database the tests may create schemas in"
  # one directory the server's user owns: it writes all three
  local home="$work/postgres"
  local data="$home/data" log="$home/log" password="$home/password"
  mkdir "$home"
  echo realm >"$password"
  if [ "$(id -u)" = 0 ]; then
    id postgres >/dev/null 2>&1 || fail "running as root without a postgres user to run PostgreSQL as"
    chown -R postgres "$home"
  fi
  # as CI's service: realm is a superuser, with a password over TCP, which
  # realm takes from PGPASSWORD because it refuses a url that holds one
  as_postgres "$pg_bin/initdb" -D "$data" -U realm --pwfile="$password" \
    --auth-host=scram-sha-256 --auth-local=trust -E UTF8 --no-sync >/dev/null ||
    fail "initdb failed"
  pg_data=$data
  as_postgres "$pg_bin/pg_ctl" -D "$data" -l "$log" -w start \
    -o "-c listen_addresses=127.0.0.1 -c port=$pg_port -c unix_socket_directories= -c fsync=off" >/dev/null ||
    fail "PostgreSQL did not start on port $pg_port (set REALM_BACKENDS_POSTGRES_PORT to move it): $(tail -5 "$log" 2>/dev/null)"
  export PGPASSWORD=realm
  "$pg_bin/createdb" -h 127.0.0.1 -p "$pg_port" -U realm realm_test || fail "createdb failed"
  export REALM_POSTGRES_TEST_URL="postgres://realm@127.0.0.1:$pg_port/realm_test?sslmode=disable"
  echo "backends: started $("$pg_bin/postgres" --version) on port $pg_port" >&2
  local here theirs
  here=$("$pg_bin/postgres" --version | sed 's/[^0-9]*\([0-9]*\).*/\1/')
  theirs=$(sed -n 's|.*image: postgres:\([0-9]*\).*|\1|p' "$ci")
  if [ -n "$theirs" ] && [ "$here" != "$theirs" ]; then
    echo "backends: CI's postgres job runs PostgreSQL $theirs: a pass here is a pass on $here" >&2
  fi
}

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

# Prints the path of the etcd CI runs, downloading its release when .bin/
# does not hold it.
etcd_bin() {
  local version os arch ext archive url bin sum
  version=$(sed -n 's|.*image: gcr.io/etcd-development/etcd:\(v[^ ]*\)$|\1|p' "$ci")
  [ -n "$version" ] || fail "found no etcd version in .github/workflows/ci.yml"
  bin="$root/.bin/etcd-$version"
  if [ -x "$bin" ]; then
    echo "$bin"
    return
  fi
  os=$(go env GOOS) arch=$(go env GOARCH)
  case $os in
  linux) ext=tar.gz ;;
  darwin) ext=zip ;;
  *) fail "no etcd release for $os: set REALM_ETCD_TEST_ENDPOINTS to a running etcd" ;;
  esac
  archive="etcd-$version-$os-$arch.$ext"
  url="https://github.com/etcd-io/etcd/releases/download/$version"
  echo "backends: downloading $archive" >&2
  curl -sSfL -o "$work/$archive" "$url/$archive" || fail "could not download $url/$archive"
  sum=$(curl -sSfL "$url/SHA256SUMS" | awk -v f="$archive" '$2 == f {print $1}')
  [ -n "$sum" ] && [ "$sum" = "$(sha256 "$work/$archive")" ] || fail "$archive does not match the release's SHA256SUMS"
  local member="etcd-$version-$os-$arch/etcd"
  if [ "$ext" = zip ]; then
    unzip -q "$work/$archive" "$member" -d "$work"
  else
    tar -xzf "$work/$archive" -C "$work" "$member"
  fi
  mkdir -p "$root/.bin"
  mv "$work/$member" "$bin"
  echo "$bin"
}

start_etcd() {
  local bin endpoint="http://127.0.0.1:$etcd_port"
  bin=$(etcd_bin)
  "$bin" --data-dir "$work/etcd" --listen-client-urls "$endpoint" --advertise-client-urls "$endpoint" \
    --listen-peer-urls "http://127.0.0.1:$((etcd_port + 1))" >"$work/etcd.log" 2>&1 &
  etcd_pid=$!
  for _ in $(seq 1 100); do
    sleep 0.1
    # before asking for its health: another etcd on the port would answer
    kill -0 "$etcd_pid" 2>/dev/null ||
      fail "etcd exited at startup (it takes ports $etcd_port and $((etcd_port + 1)); set REALM_BACKENDS_ETCD_PORT to move it): $(grep -m1 '"level":"fatal"' "$work/etcd.log" || tail -5 "$work/etcd.log")"
    if curl -sf "$endpoint/health" >/dev/null; then
      export REALM_ETCD_TEST_ENDPOINTS=$endpoint
      echo "backends: started $("$bin" --version | head -1) on port $etcd_port" >&2
      return
    fi
  done
  fail "etcd never became healthy: $(tail -5 "$work/etcd.log")"
}

if [ -n "${REALM_POSTGRES_TEST_URL:-}" ]; then
  echo "backends: using the PostgreSQL REALM_POSTGRES_TEST_URL names" >&2
else
  start_postgres
fi
if [ -n "${REALM_ETCD_TEST_ENDPOINTS:-}" ]; then
  echo "backends: using the etcd REALM_ETCD_TEST_ENDPOINTS names" >&2
else
  start_etcd
fi

# in the background, so that a signal to this script reaches the traps
# while the command runs; they stop it before its backends
"$@" &
cmd_pid=$!
wait "$cmd_pid"
