#!/bin/sh
# Copies the relay's backups to object storage somewhere else, and checks
# they got there. It only ever adds files: the relay prunes its own copies,
# and how long the storage keeps these is a rule on the bucket.
#
#   offsite.sh          copy now, then every OFFSITE_EVERY seconds
#   offsite.sh once     copy now, and exit 0 only if everything is there
#
# compose.yaml's "offsite" profile runs it. Settings are in .env.example.
set -u

dir="${OFFSITE_DIR:-/backups}"
every="${OFFSITE_EVERY:-3600}"
# The relay backs up every 6 hours: an older newest copy means it stopped.
max_age="${OFFSITE_MAX_AGE_MIN:-480}"
bucket="${OFFSITE_BUCKET:-}"

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $*"; }

run() {
	newest="$(find "$dir" -maxdepth 1 -type f -name 'relay-*Z.db' 2>/dev/null | sort | tail -n 1)"
	if [ -z "$newest" ]; then
		log "offsite failed: no backup in $dir yet"
		return 1
	fi
	# --immutable: a copy already there is never written over. --checksum: what
	# counts is the content, not the time on the file.
	if ! rclone copy "$dir" "offsite:$bucket" --include '/relay-*Z.db' --immutable --checksum; then
		log "offsite failed: couldn't copy to $bucket"
		return 1
	fi
	if ! rclone check "$dir" "offsite:$bucket" --include '/relay-*Z.db' --one-way; then
		log "offsite failed: $bucket doesn't match $dir"
		return 1
	fi
	# After the copy: whatever there is goes off the host even so.
	if [ -z "$(find "$newest" -mmin "-$max_age" 2>/dev/null)" ]; then
		log "offsite failed: the newest backup, ${newest##*/}, is over $max_age minutes old. Is the relay backing up?"
		return 1
	fi
	log "offsite ok: ${newest##*/} is in $bucket"
}

# Tells a monitor that a copy worked. It alerts when it stops hearing this,
# which also covers a host that is down.
beat() {
	[ -n "${OFFSITE_HEARTBEAT_URL:-}" ] || return 0
	wget -q -T 20 -O /dev/null "$OFFSITE_HEARTBEAT_URL" || log "couldn't reach the heartbeat URL"
}

for v in OFFSITE_BUCKET RCLONE_CONFIG_OFFSITE_ENDPOINT RCLONE_CONFIG_OFFSITE_ACCESS_KEY_ID RCLONE_CONFIG_OFFSITE_SECRET_ACCESS_KEY; do
	eval "val=\${$v:-}"
	if [ -z "$val" ]; then
		log "offsite failed: $v is empty. Set the OFFSITE_ lines in .env"
		exit 2
	fi
done

if [ "${1:-}" = once ]; then
	run || exit 1
	beat
	exit 0
fi

trap 'exit 0' TERM INT
# The relay's first backup is a minute after it starts.
sleep "${OFFSITE_WAIT:-120}" & wait $!
while :; do
	if run; then beat; fi
	sleep "$every" & wait $!
done
