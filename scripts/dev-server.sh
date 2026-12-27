#!/usr/bin/env bash
# Runs a throwaway realm server with the UI, to try a change by hand:
#
#   ./scripts/dev-server.sh [--auth] [--port N] dir
#
# It builds the UI in the working tree (http/realm-ui/dist, which the binary
# embeds; so one run at a time in a checkout) and the binary into dir,
# starts the server on port 18100 and in-memory storage with inheritance
# on, and prints these lines, the last once /readyz answers:
#
#   pid: <this script's>         stop the server by stopping this
#   binary: <dir>/realm          the same build, for `realm client`
#   config: <dir>/client.json    as REALM_CONFIG, sends `realm client` here,
#                                unless REALM_ADDRESS names another server
#   log: <dir>/server.log        every request: the server runs with --debug
#   admin key: realm_admin_…     with --auth
#   ready: http://127.0.0.1:<port>
#
# It then runs until it is interrupted or terminated, and stops the server
# with it. dir is kept, so that its log outlives the server.
#
# Without --auth anyone may read and write, as `realm server --dev` allows.
# With --auth the server requires credentials, as a deployment does: the
# admin key printed is made for this run, and creates the other keys
# (`realm client keys create`). No sign-in provider is configured, so nobody
# can sign in to the UI.
set -euo pipefail

usage() {
  echo "usage: $0 [--auth] [--port N] dir" >&2
  exit 2
}

auth=
port=18100
dir=
while [ $# -gt 0 ]; do
  case $1 in
  --auth) auth=1 ;;
  --port)
    port=${2:?--port needs a number}
    shift
    ;;
  -*) usage ;;
  *) dir=$1 ;;
  esac
  shift
done
[ -n "$dir" ] || usage

root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$dir"
dir=$(cd "$dir" && pwd)
bin="$dir/realm"
log="$dir/server.log"
addr="http://127.0.0.1:$port"
pid=

fail() {
  echo "dev-server: $*" >&2
  exit 1
}

stop() {
  [ -n "$pid" ] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null || true
}
trap stop EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# before the build, which takes most of a minute
if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
  fail "port $port is taken: --port moves the server"
fi
echo "pid: $$"

(
  cd "$root/http/realm-ui"
  # only when the lockfile changed since the last install: `npm ci` replaces
  # node_modules, which fails a lint or a test reading them meanwhile
  [ node_modules/.package-lock.json -nt package-lock.json ] || npm ci
  npm run build
) >"$dir/ui-build.log" 2>&1 || fail "the UI did not build: see $dir/ui-build.log"
(cd "$root" && go build -tags=ui -o "$bin" .) || fail "the server did not build"
echo "binary: $bin"
# a config of its own, so that `realm client` reads no other on the machine
echo "{\"client\":{\"address\":\"$addr\"}}" >"$dir/client.json"
echo "config: $dir/client.json"
echo "log: $log"

if [ -n "$auth" ]; then
  # The config refers to the secrets by environment variable, as deployments
  # do, and realm makes them.
  cat >"$dir/server.json" <<EOF
{"server":{"storage":"bigcache","options":{},"port":"$port","inheritable":true,
  "auth":{"secret":"\${REALM_SECRET}","adminKeyHashes":["\${REALM_ADMIN_KEY_HASH}"]}}}
EOF
  REALM_SECRET=$("$bin" generate secret)
  { read -r admin && read -r REALM_ADMIN_KEY_HASH; } < <("$bin" generate admin-key)
  export REALM_SECRET REALM_ADMIN_KEY_HASH
  echo "admin key: $admin"
  "$bin" server --debug --config "$dir/server.json" >"$log" 2>&1 &
else
  "$bin" server --dev --debug --port "$port" >"$log" 2>&1 &
fi
pid=$!

wait_ready() {
  for _ in $(seq 1 100); do
    sleep 0.1
    # before asking whether it is ready: another server on the port would answer
    kill -0 "$pid" 2>/dev/null || fail "the server exited at startup (is port $port taken? --port moves it): $(tail -3 "$log")"
    [ "$(curl -s -o /dev/null -w '%{http_code}' "$addr/readyz")" = 200 ] && return
  done
  fail "the server never became ready: $(tail -3 "$log")"
}
wait_ready
echo "ready: $addr"

# not exec: the traps stop the server
wait "$pid"
