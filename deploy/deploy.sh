#!/usr/bin/env bash
# Nasazení Avataru z Macu: avatar-api (+ Caddy + cloudflared) na JODU,
# worker jako launchd agent na tomhle Macu (M2: sparkctl i ssh na GPU stroj).
# Idempotentní: tokeny, tunel a DNS se zakládají jen jednou.
#
#   deploy/deploy.sh api        # JODA
#   deploy/deploy.sh worker     # tenhle Mac (spouštět na M2)
#   deploy/deploy.sh all
#
# JODA: ~/deploy/Avatar/{api,data,deploy}; .env a cloudflared/ creds zůstávají tam.
# Data: ~/pool-avatar (fotky, výsledky) a ~/pool-avatar/db (SQLite) — datasety
# ZFS zakládá vlastník předem, skript je jen kontroluje.
# Mac: ~/deploy/Avatar/worker/{avatar-api,run-worker.sh,worker.env,worker.log}.
# Každé nasazení zapíše řádek do ~/deploy/events.jsonl na JODĚ.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
JODA=${JODA:-joda}
PUBLIC_HOST=avatar-api.ol1n.com
LABEL=com.ol1n.avatar-worker
what=${1:-}
REV=$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)

log_event() { # kind detail
  ssh "$JODA" "mkdir -p ~/deploy && printf '%s\n' '{\"ts\":\"$(date -u +%FT%TZ)\",\"src\":\"avatar-deploy\",\"kind\":\"$1\",\"detail\":\"$2 rev=$REV\"}' >> ~/deploy/events.jsonl" \
    || echo "varování: zápis do events.jsonl selhal" >&2
}

deploy_api() {
  echo "== JODA: kontrola datasetů"
  ssh "$JODA" 'test -d ~/pool-avatar && test -d ~/pool-avatar/db' || {
    echo "chybí ~/pool-avatar nebo ~/pool-avatar/db na JODĚ (datasety ZFS zakládá vlastník)" >&2
    exit 1
  }

  echo "== JODA: sync"
  ssh "$JODA" 'mkdir -p ~/deploy/Avatar'
  rsync -a --delete --exclude bin/ --exclude storage/ "$ROOT/api" "$ROOT/data" "$JODA":deploy/Avatar/
  rsync -a --delete --exclude .env --exclude 'cloudflared/*.json' --exclude cloudflared/config.yml \
    --exclude worker/ "$ROOT/deploy" "$JODA":deploy/Avatar/
  # .dockerignore patří do kořene kontextu buildu (~/deploy/Avatar).
  rsync -a "$ROOT/.dockerignore" "$JODA":deploy/Avatar/

  echo "== JODA: tokeny, tunel, compose up"
  ssh "$JODA" PUBLIC_HOST="$PUBLIC_HOST" bash -s <<'REMOTE'
set -euo pipefail
cd ~/deploy/Avatar/deploy
if [ ! -f .env ]; then
  sed -e "s/^WORKER_TOKEN=.*/WORKER_TOKEN=$(openssl rand -hex 32)/" \
      -e "s/^ADMIN_TOKEN=.*/ADMIN_TOKEN=$(openssl rand -hex 32)/" \
      -e "s|^AVATAR_POOL_DIR=.*|AVATAR_POOL_DIR=$HOME/pool-avatar|" \
      -e "s/^AVATAR_UID=.*/AVATAR_UID=$(id -u)/" \
      -e "s/^AVATAR_GID=.*/AVATAR_GID=$(id -g)/" .env.example > .env
  chmod 600 .env
  echo "vytvořen .env"
fi
if [ ! -f cloudflared/config.yml ]; then
  # --config /dev/null: nikdy nesáhnout po ~/.cloudflared/config.yml (jiný tunel).
  cf() { cloudflared tunnel --config /dev/null --origincert ~/.cloudflared/cert.pem "$@" 2>/dev/null; }
  tunnel_id() { cf list -o json | python3 -c \
    'import sys,json;print(next((t["id"] for t in json.load(sys.stdin) if t["name"]=="avatar"),""))'; }
  ID=$(tunnel_id)
  [ -n "$ID" ] || { cf create avatar >/dev/null; ID=$(tunnel_id); }
  [ -n "$ID" ] || { echo "tunel avatar se nepodařilo založit" >&2; exit 1; }
  # cloudflared v kontejneru běží jako nonroot: creds musí být čitelné.
  install -m 644 ~/.cloudflared/"$ID".json cloudflared/"$ID".json
  sed "s/<TUNNEL-ID>/$ID/g" cloudflared/config.yml.example > cloudflared/config.yml
  cf route dns "$ID" "$PUBLIC_HOST"
  echo "tunel avatar = $ID"
fi
docker compose up -d --build
docker compose ps
REMOTE
  log_event deploy "api"

  echo "== kontrola"
  curl -s -m 10 -o /dev/null -w "https://$PUBLIC_HOST/health → %{http_code}\n" "https://$PUBLIC_HOST/health" || true
}

deploy_worker() {
  [ "$(uname -s)" = Darwin ] || { echo "worker se nasazuje na Macu (launchd)" >&2; exit 1; }
  command -v sparkctl >/dev/null || echo "varování: sparkctl není v PATH; launchd ho hledá v ~/.local/bin" >&2
  local dir=$HOME/deploy/Avatar/worker
  mkdir -p "$dir/work"
  chmod 700 "$dir" "$dir/work"

  echo "== build"
  (cd "$ROOT/api" && CGO_ENABLED=0 go build -trimpath -o "$dir/avatar-api.new" ./cmd/avatar-api)
  mv "$dir/avatar-api.new" "$dir/avatar-api"   # atomicky, běžící worker dojede se starou
  install -m 755 "$ROOT/deploy/worker/run-worker.sh" "$dir/run-worker.sh"

  if [ ! -f "$dir/worker.env" ]; then
    TOKEN=$(ssh "$JODA" 'sed -n "s/^WORKER_TOKEN=//p" ~/deploy/Avatar/deploy/.env')
    [ -n "$TOKEN" ] || { echo "na JODĚ není WORKER_TOKEN; nejdřív deploy.sh api" >&2; exit 1; }
    (umask 077; sed "s/^WORKER_TOKEN=.*/WORKER_TOKEN=$TOKEN/" "$ROOT/deploy/worker/worker.env.example" > "$dir/worker.env")
    echo "vytvořen worker.env"
  fi

  echo "== launchd"
  local plist=$HOME/Library/LaunchAgents/$LABEL.plist
  mkdir -p "$(dirname "$plist")"
  sed -e "s|__DIR__|$dir|g" -e "s|__HOME__|$HOME|g" "$ROOT/deploy/worker/$LABEL.plist" > "$plist"
  plutil -lint "$plist" >/dev/null
  # bootout pošle SIGTERM: worker vrátí lease a skončí, pak se načte nová verze.
  launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
  launchctl bootstrap "gui/$(id -u)" "$plist"
  launchctl print "gui/$(id -u)/$LABEL" | grep -E '^\s*(state|pid) ' || true
  log_event deploy "worker host=$(hostname -s)"
  echo "log: $dir/worker.log"
}

case "$what" in
  api) deploy_api ;;
  worker) deploy_worker ;;
  all) deploy_api; deploy_worker ;;
  *) echo "použití: $0 api|worker|all" >&2; exit 2 ;;
esac
