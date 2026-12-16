#!/bin/bash
# Spouští ho launchd (com.ol1n.avatar-worker). Načte worker.env vedle sebe
# a předá řízení binárce; SIGTERM od launchd tak dostane přímo worker,
# který před koncem vrátí lease brokeru.
set -euo pipefail
dir=$(cd "$(dirname "$0")" && pwd)
set -a
# shellcheck disable=SC1091
. "$dir/worker.env"
set +a
export AVATAR_WORKER_DIR="$dir/work"
exec "$dir/avatar-api"
