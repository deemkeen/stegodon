#!/usr/bin/env bash
# Server-side deploy of a stegodon release, for setups that run stegodon with
# Docker Compose (see DOCKER.md, "Automatic deployment"). The release workflow
# connects over SSH and sends "deploy X.Y.Z"; the script
#   1. pulls the image and checks that it is version X.Y.Z,
#   2. stops the container and backs up the database,
#   3. starts the new version and waits until it reports healthy.
#
# Install it on the server and bind the deploy key to it in
# ~/.ssh/authorized_keys, so the key can run nothing else:
#
#   restrict,command="/opt/stegodon/deploy-server.sh" ssh-ed25519 AAAA... github-deploy
#
# Settings can be put in deploy.conf next to this script (shell syntax):
#
#   COMPOSE_DIR      directory with docker-compose.yml (default: this script's directory)
#   SERVICE          compose service name (default: stegodon)
#   BACKUP_DIR       where database backups go (default: $COMPOSE_DIR/backups)
#   KEEP_BACKUPS     number of backups to keep (default: 3)
#   HEALTH_TIMEOUT   seconds to wait for a healthy container (default: 900)
#
# The compose service must use a moving image tag such as :latest; a pinned
# version tag is never updated by a pull (the version check reports that).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
if [ -f "$SCRIPT_DIR/deploy.conf" ]; then
	# shellcheck source=/dev/null
	. "$SCRIPT_DIR/deploy.conf"
fi
COMPOSE_DIR="${COMPOSE_DIR:-$SCRIPT_DIR}"
SERVICE="${SERVICE:-stegodon}"
BACKUP_DIR="${BACKUP_DIR:-$COMPOSE_DIR/backups}"
KEEP_BACKUPS="${KEEP_BACKUPS:-3}"
# The first start after an upgrade may run long migrations (see DOCKER.md)
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-900}"
# Where the image keeps its data (database, keys, avatars)
DATA_MOUNT=/home/stegodon/.config/stegodon

log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*"; }
fail() { echo "error: $*" >&2; exit 1; }

# Only "deploy X.Y.Z" is accepted (also when called by hand)
request="${SSH_ORIGINAL_COMMAND:-$*}"
read -r cmd version extra <<<"$request" || true
if [ "${cmd:-}" != "deploy" ] || [ -n "${extra:-}" ] ||
	[[ ! "${version:-}" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
	echo "usage: deploy X.Y.Z" >&2
	exit 2
fi

cd "$COMPOSE_DIR"
[ -n "$(docker compose config --services 2>/dev/null | grep -x "$SERVICE")" ] ||
	fail "no compose service '$SERVICE' in $COMPOSE_DIR"

# One deploy at a time
exec 9>"$COMPOSE_DIR/.deploy.lock"
flock -n 9 || fail "another deploy is running"

container="$(docker compose ps -a -q "$SERVICE")"
[ -n "$container" ] || fail "service '$SERVICE' has no container yet; start it once with docker compose up -d"
image="$(docker inspect "$container" --format '{{.Config.Image}}')"
running="$(docker inspect "$container" --format '{{index .Config.Labels "org.opencontainers.image.version"}}')"
data_dir="$(docker inspect "$container" --format "{{range .Mounts}}{{if eq .Destination \"$DATA_MOUNT\"}}{{.Source}}{{end}}{{end}}")"
[ -n "$data_dir" ] || fail "no volume mounted at $DATA_MOUNT, nothing to back up"

log "Pulling $image"
docker compose pull --quiet "$SERVICE"
pulled="$(docker image inspect "$image" --format '{{index .Config.Labels "org.opencontainers.image.version"}}')"
[ "$pulled" = "$version" ] || fail "pulled image $image is version '$pulled', expected $version"

log "Running version: ${running:-unknown}, deploying: $version"
log "Stopping $SERVICE"
docker compose stop --timeout 45 "$SERVICE"

# Consistent copy of the stopped database (WAL files included)
backup="$BACKUP_DIR/$(date -u +%Y%m%d-%H%M%S)_${running:-unknown}"
mkdir -p "$backup"
chmod 700 "$BACKUP_DIR"
cp -a "$data_dir"/database.db* "$backup"/
log "Database backed up to $backup ($(du -sh "$backup" | cut -f1))"
ls -1dt "$BACKUP_DIR"/*/ | tail -n +$((KEEP_BACKUPS + 1)) | xargs -r rm -rf

log "Starting $version"
docker compose up -d "$SERVICE"
container="$(docker compose ps -q "$SERVICE")"

deadline=$((SECONDS + HEALTH_TIMEOUT))
while :; do
	state="$(docker inspect "$container" --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}')"
	case "$state" in
	"running healthy") break ;;
	running*) ;;
	*)
		docker logs --tail 50 "$container" >&2 || true
		fail "container is $state (backup of the previous database: $backup)"
		;;
	esac
	if [ "$SECONDS" -ge "$deadline" ]; then
		docker logs --tail 50 "$container" >&2 || true
		fail "not healthy after ${HEALTH_TIMEOUT}s: $state (backup of the previous database: $backup)"
	fi
	sleep 5
done

docker image prune -f >/dev/null || true
log "Deployed stegodon $version"
