#!/bin/sh
# remote-swap.sh — installs the uploaded release on the server, verifies it and
# rolls back to the last verified release when it is not healthy.
#
# The deploy workflow uploads clock.new and this script beside the live binary,
# then starts the script detached from the SSH session (setsid nohup), so a
# dropped connection can no longer stop it between the swap and the rollback.
# The workflow follows the outcome through the status file.
#
# Files in the release directory:
#   clock        the binary systemd runs
#   clock.new    the uploaded release (consumed)
#   clock.good   the last release that passed the health check; only a verified
#                release ever lands here, so an interrupted deploy cannot turn
#                an unverified binary into the rollback target
#   .deploy-status  one line: "<state> <detail>", state is running, ok,
#                rolled-back or rollback-failed
#
# Exit status: 0 ok, 1 rolled back, 2 rollback failed, 3 another deploy runs,
# 4 bad input. Nothing from the journal is printed: the service logs may
# contain account data, and the workflow log is visible to repository readers.
set -u

dir=${CLOCK_RELEASE_DIR:-/var/www/clock/current}
unit=${CLOCK_UNIT:-clock}
wait_s=${CLOCK_HEALTH_WAIT:-20}
status_file=$dir/.deploy-status

say() { printf '%s remote-swap: %s\n' "$(date -u +%FT%TZ)" "$*"; }

# set_status writes the status file atomically.
set_status() {
	printf '%s\n' "$*" >"$status_file.tmp" && mv -f "$status_file.tmp" "$status_file"
}

case $wait_s in
'' | *[!0-9]*)
	say "CLOCK_HEALTH_WAIT must be a non-negative integer, got '$wait_s'"
	exit 4
	;;
esac

# One deploy at a time on this host, whatever the workflow does.
exec 9>"$dir/.deploy.lock"
if ! flock -n 9; then
	say "another deploy is running"
	exit 3
fi

if [ ! -f "$dir/clock.new" ]; then
	set_status "rollback-failed no uploaded release (clock.new) found"
	say "no clock.new to install"
	exit 4
fi
set_status "running installing the new release"

# healthy: active, and neither restarted nor replaced over wait_s seconds. With
# Type=notify, the restart itself already waited for READY=1.
healthy() {
	systemctl is-active --quiet "$unit" || return 1
	pid=$(systemctl show -p MainPID --value "$unit")
	restarts=$(systemctl show -p NRestarts --value "$unit")
	sleep "$wait_s"
	systemctl is-active --quiet "$unit" &&
		[ "$pid" = "$(systemctl show -p MainPID --value "$unit")" ] &&
		[ "$restarts" = "$(systemctl show -p NRestarts --value "$unit")" ]
}

# install_copy atomically replaces dst with a copy of src.
install_copy() {
	cp -p "$1" "$2.tmp" && mv -f "$2.tmp" "$2"
}

# Bootstrap: the first run of this script trusts the release that is running
# now, which the previous deploy verified, as the rollback target.
if [ ! -e "$dir/clock.good" ] && [ -e "$dir/clock" ] && systemctl is-active --quiet "$unit"; then
	install_copy "$dir/clock" "$dir/clock.good" || say "could not record the running release as known-good"
fi

chmod +x "$dir/clock.new" && mv -f "$dir/clock.new" "$dir/clock" || {
	set_status "rollback-failed could not install clock.new"
	exit 2
}

if sudo -n systemctl restart "$unit" && healthy; then
	if install_copy "$dir/clock" "$dir/clock.good"; then
		set_status "ok $(systemctl show -p StatusText --value "$unit")"
	else
		set_status "ok but the release could not be recorded as known-good"
	fi
	say "new release is healthy"
	exit 0
fi

say "new release is not healthy; rolling back"
if [ ! -e "$dir/clock.good" ]; then
	set_status "rollback-failed no known-good release to roll back to"
	say "no known-good release; the service stays on the failing one"
	exit 2
fi
if ! install_copy "$dir/clock.good" "$dir/clock"; then
	set_status "rollback-failed could not restore clock.good"
	exit 2
fi
# A crash-looping release may have hit the start limit; clear it, or the
# restart below is refused and the old release stays down.
sudo -n systemctl reset-failed "$unit" || say "reset-failed was refused; trying the restart anyway"
if sudo -n systemctl restart "$unit" && healthy; then
	set_status "rolled-back the previous release is running again"
	say "rolled back to the last known-good release"
	exit 1
fi
set_status "rollback-failed the known-good release did not come back up"
say "rollback failed; manual action needed"
exit 2
