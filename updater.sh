#!/bin/sh
set -u
cd "$VIGIE_DIR" || exit 1
source_dir=${VIGIE_SOURCE:-$VIGIE_DIR}
box=${VIGIE_UPDATE_DIR:-/update}

report() {
  printf '%s %s\n' "$1" "$2" >"$box/status.tmp" && mv -f "$box/status.tmp" "$box/status"
  echo "update $2: $1"
}

image() {
  sed -n 's/^VIGIE_IMAGE=//p' .env 2>/dev/null
}

apply() {
  if [ -d "$source_dir/.git" ]; then
    git -C "$source_dir" fetch --tags --force origin || return 1
    git -C "$source_dir" merge --ff-only "v$1" || return 1
  fi
  if [ -n "$(image)" ]; then
    docker compose pull vigie || return 1
  else
    docker compose build --pull vigie || return 1
  fi
  docker compose up -d --no-build vigie || return 1
  sleep 3
  running=$(docker compose exec -T vigie /vigie version </dev/null)
  [ "$running" = "$1" ] && return 0
  echo "expected version $1, running version $running"
  return 1
}

if [ ! -d "$source_dir/.git" ] && [ -z "$(image)" ]; then
  echo "nothing to update from: this folder is not a git clone and VIGIE_IMAGE is not set"
  exec sleep 2147483647
fi

echo "updater ready"
while :; do
  date +%s >"$box/alive"
  if [ -f "$box/request" ]; then
    target=$(head -c 20 "$box/request")
    if [ "$(printf '%s' "$target" | tr -dc '0-9.')" = "$target" ] && printf '%s' "$target" | grep -qE '^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$'; then
      report running "$target"
      rm -f "$box/request"
      if apply "$target" >"$box/log" 2>&1; then
        report "done" "$target"
      else
        report failed "$target"
      fi
    else
      rm -f "$box/request"
    fi
  fi
  sleep 5
done
