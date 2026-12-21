#!/usr/bin/env bash
# Keep the Claude Code OAuth token fresh by letting the OFFICIAL `claude` CLI
# refresh it the moment it expires. Run as a long-lived systemd service
# (claude-token-refresh.service): it sleeps until the token's expiry, wakes,
# lets `claude` do the refresh, then sleeps again until the next expiry. No
# polling — `claude` is invoked at most once per token lifetime (~8h), so it
# spends a negligible amount of the subscription quota the widget reports.
#
# Why the CLI and not an in-process refresh: the platform.claude.com token
# endpoint 429s a hand-rolled refresh (it appears to single out the genuine
# client), but `claude` refreshes fine from this host. `claude` only refreshes
# an expired / about-to-expire token, never a healthy one, so we wake at expiry.
set -uo pipefail

# The CLI refreshes the profile in CLAUDE_CONFIG_DIR (default ~/.claude), so the
# expiry is read from that profile's credentials file and nowhere else.
PROFILE_DIR="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
CREDS="${CLAUDE_CREDENTIALS_PATH:-$PROFILE_DIR/.credentials.json}"
CLAUDE_BIN="${CLAUDE_BIN:-$HOME/.local/bin/claude}"
PROMPT="${CLAUDE_REFRESH_PROMPT:-ok}"
GRACE="${CLAUDE_REFRESH_GRACE_SECONDS:-5}" # wake this long after expiry
MAX_SLEEP="${CLAUDE_REFRESH_MAX_SLEEP:-21600}" # re-check at least every 6h (clock-skew safety)
READ_RETRY=60    # an unreadable credentials file is re-read, never "refreshed"
MIN_BACKOFF=900  # 15m
MAX_BACKOFF=7200 # 2h

# Fail fast (systemd restarts the unit) when a prerequisite is missing, instead
# of misreading every check as "expired" and invoking claude in a loop.
if ! command -v jq >/dev/null 2>&1; then
	echo "jq is not installed; cannot read the token expiry" >&2
	exit 1
fi
if [ ! -x "$CLAUDE_BIN" ]; then
	echo "claude CLI not executable at $CLAUDE_BIN (set CLAUDE_BIN)" >&2
	exit 1
fi
# Watching one profile while the CLI refreshes another would spend the other
# account's quota on every backoff round and never see a refresh.
if [ "$(realpath -m -- "$CREDS")" != "$(realpath -m -- "$PROFILE_DIR/.credentials.json")" ]; then
	echo "CLAUDE_CREDENTIALS_PATH ($CREDS) is not the credentials file of the profile the CLI uses" \
		"($PROFILE_DIR/.credentials.json); set CLAUDE_CONFIG_DIR to that profile instead" >&2
	exit 1
fi
# The sleeps below need plain numbers: 0 or a negative cap would spin the loop.
if ! [[ $MAX_SLEEP =~ ^[0-9]+$ ]] || [ "$MAX_SLEEP" -lt 1 ]; then
	echo "CLAUDE_REFRESH_MAX_SLEEP must be a positive number of seconds, got '$MAX_SLEEP'" >&2
	exit 1
fi
if ! [[ $GRACE =~ ^[0-9]+$ ]]; then
	echo "CLAUDE_REFRESH_GRACE_SECONDS must be a non-negative number of seconds, got '$GRACE'" >&2
	exit 1
fi

# read_exp_ms prints the token's expiresAt (ms since the epoch). It fails when
# the file cannot be read or parsed, or carries no positive numeric expiry, so
# a read problem is never mistaken for a confirmed expiry.
read_exp_ms() {
	local v
	v=$(jq -er '.claudeAiOauth.expiresAt' "$CREDS" 2>/dev/null) || return 1
	[[ $v =~ ^[0-9]+$ ]] && [ "$v" -gt 0 ] || return 1
	echo "$v"
}

fails=0
while true; do
	if ! exp_ms=$(read_exp_ms); then
		echo "cannot read a valid expiresAt from $CREDS; re-checking in ${READ_RETRY}s" >&2
		sleep "$READ_RETRY"
		continue
	fi
	exp=$(( exp_ms / 1000 ))
	now=$(date +%s)
	wait=$(( exp - now + GRACE ))

	# Token still valid: sleep until just past its expiry (capped, so an external
	# refresh or a clock change is picked up within MAX_SLEEP).
	if [ "$wait" -gt 0 ]; then
		[ "$wait" -gt "$MAX_SLEEP" ] && wait="$MAX_SLEEP"
		echo "token valid for $(( (exp - now) / 60 ))m; sleeping ${wait}s"
		sleep "$wait"
		continue
	fi

	# Confirmed expired: let claude refresh it. -k kills a CLI that ignores the
	# TERM sent at the 90s mark.
	echo "token expired; invoking claude to refresh"
	timeout -k 10 90 "$CLAUDE_BIN" -p "$PROMPT" >/dev/null 2>&1
	rc=$?
	new_ms=$(read_exp_ms) || new_ms=0
	if [ "$new_ms" -gt "$exp_ms" ]; then
		fails=0
		echo "refreshed: expiresAt -> $(date -d "@$(( new_ms / 1000 ))" '+%F %T %Z') (claude rc=$rc)"
		continue
	fi

	# Refresh did not take: back off (15m → 30m → 1h → cap 2h) so a throttled
	# endpoint is not hammered, then retry.
	fails=$(( fails + 1 ))
	sh=$(( fails - 1 )); [ "$sh" -gt 3 ] && sh=3
	back=$(( MIN_BACKOFF << sh )); [ "$back" -gt "$MAX_BACKOFF" ] && back="$MAX_BACKOFF"
	echo "refresh failed (claude rc=$rc, expiresAt unchanged); retrying in $(( back / 60 ))m" >&2
	sleep "$back"
done
