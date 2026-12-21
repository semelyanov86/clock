#!/bin/sh
# test-remote-swap.sh — exercises remote-swap.sh against fake sudo/systemctl in
# a temporary directory. No real service, sudo or network is touched.
# Usage: sh deploy/test-remote-swap.sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
script=$here/remote-swap.sh
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT

# The fake systemd: a release whose content is "good" runs; "bad" exits at
# once, like a binary that fails its first frame setup. STATE_DIR keeps the
# fake unit state; reset-failed is recorded so the test can see it.
mkdir -p "$root/bin"
cat >"$root/bin/systemctl" <<'EOF'
#!/bin/sh
state=$STATE_DIR/unit
case $1 in
restart)
	if [ -e "$STATE_DIR/start-limit" ]; then exit 1; fi
	if [ "$(cat "$RELEASE_DIR/clock")" = good ]; then echo active >"$state"; exit 0; fi
	echo failed >"$state"; exit 1 ;;
is-active)
	[ "$(cat "$state" 2>/dev/null)" = active ] ;;
reset-failed)
	echo yes >"$STATE_DIR/reset"; rm -f "$STATE_DIR/start-limit" ;;
show)
	case $3 in MainPID) echo 4242 ;; NRestarts) echo 0 ;; StatusText) echo "ok" ;; esac ;;
esac
EOF
cat >"$root/bin/sudo" <<'EOF'
#!/bin/sh
[ "$1" = -n ] && shift
exec "$@"
EOF
chmod +x "$root/bin/systemctl" "$root/bin/sudo"

fails=0
# run_case name: prepares nothing; callers set up $rel before calling.
check() {
	name=$1 want_exit=$2 want_state=$3 want_clock=$4
	set +e
	PATH="$root/bin:$PATH" STATE_DIR="$st" RELEASE_DIR="$rel" CLOCK_RELEASE_DIR="$rel" \
		CLOCK_HEALTH_WAIT=0 sh "$script" >"$st/log" 2>&1
	got=$?
	set -e
	state=$(cut -d' ' -f1 "$rel/.deploy-status")
	clock=$(cat "$rel/clock" 2>/dev/null || echo none)
	if [ "$got" != "$want_exit" ] || [ "$state" != "$want_state" ] || [ "$clock" != "$want_clock" ]; then
		echo "FAIL $name: exit $got state $state clock $clock (want $want_exit $want_state $want_clock)"
		sed 's/^/    /' "$st/log"
		fails=$((fails + 1))
	else
		echo "ok   $name"
	fi
}

fresh() {
	rel=$root/$1/rel st=$root/$1/state
	mkdir -p "$rel" "$st"
}

# 1. A healthy release is installed and becomes the known-good one.
fresh good
echo good >"$rel/clock"; echo active >"$st/unit"; echo good >"$rel/clock.new"
check "healthy release" 0 ok good
[ "$(cat "$rel/clock.good")" = good ] || { echo "FAIL healthy release: clock.good not recorded"; fails=$((fails + 1)); }

# 2. A failing release is rolled back to the known-good one.
fresh bad
echo good >"$rel/clock"; echo good >"$rel/clock.good"; echo active >"$st/unit"; echo bad >"$rel/clock.new"
check "failing release rolls back" 1 rolled-back good
[ -e "$st/reset" ] || { echo "FAIL rollback: reset-failed not called"; fails=$((fails + 1)); }

# 3. A failing release that hit the start limit still rolls back (reset-failed).
fresh limit
echo good >"$rel/clock.good"; echo good >"$rel/clock"; echo active >"$st/unit"; echo bad >"$rel/clock.new"
cat >"$root/bin/sudo" <<'EOF'
#!/bin/sh
[ "$1" = -n ] && shift
if [ "$2" = restart ] && [ "$(cat "$RELEASE_DIR/clock")" = bad ]; then touch "$STATE_DIR/start-limit"; fi
exec "$@"
EOF
check "start limit is cleared before the rollback" 1 rolled-back good
cat >"$root/bin/sudo" <<'EOF'
#!/bin/sh
[ "$1" = -n ] && shift
exec "$@"
EOF

# 4. No known-good release and the service is down: nothing to roll back to.
fresh none
echo bad >"$rel/clock.new"
check "no known-good release" 2 rollback-failed bad

# 5. An unverified binary left by an interrupted deploy is never trusted.
fresh interrupted
echo bad >"$rel/clock"; echo failed >"$st/unit"; echo bad >"$rel/clock.new"
check "interrupted deploy leaves no false rollback target" 2 rollback-failed bad
[ ! -e "$rel/clock.good" ] || { echo "FAIL interrupted: an unverified binary became clock.good"; fails=$((fails + 1)); }

# 6. Bad input.
fresh input
echo good >"$rel/clock"
set +e
PATH="$root/bin:$PATH" STATE_DIR="$st" RELEASE_DIR="$rel" CLOCK_RELEASE_DIR="$rel" CLOCK_HEALTH_WAIT=x sh "$script" >/dev/null 2>&1
[ $? = 4 ] && echo "ok   rejects a malformed wait" || { echo "FAIL malformed wait accepted"; fails=$((fails + 1)); }
set -e

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all remote-swap cases passed"
