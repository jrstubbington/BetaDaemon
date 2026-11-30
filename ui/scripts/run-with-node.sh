#!/bin/sh
set -eu

node_major() {
	ver="$("$1" -v 2>/dev/null || true)"
	ver="${ver#v}"
	major="${ver%%.*}"
	case "$major" in
		''|*[!0-9]*) echo 0 ;;
		*) echo "$major" ;;
	esac
}

node_version_score() {
	ver="$("$1" -v 2>/dev/null || true)"
	ver="${ver#v}"
	IFS=. read -r maj min pat <<EOF
$ver
EOF
	maj="${maj:-0}"
	min="${min:-0}"
	pat="${pat:-0}"
	case "$maj$min$pat" in
		''|*[!0-9]*) echo 0 ;;
		*) echo $((maj * 1000000 + min * 1000 + pat)) ;;
	esac
}

NODE_BIN=""

# 1. Prefer node on PATH if major version >= 20 (e.g. winnow-dev distrobox or modern hosts)
if PATH_NODE="$(command -v node 2>/dev/null || true)" && [ -n "$PATH_NODE" ] && [ -x "$PATH_NODE" ]; then
	if [ "$(node_major "$PATH_NODE")" -ge 20 ]; then
		NODE_BIN="$PATH_NODE"
	fi
fi

# 2. Fallback to version managers or Playwright cached Node (>= 20)
if [ -z "$NODE_BIN" ]; then
	BEST_SCORE=0
	for candidate in \
		"$HOME"/.nvm/versions/node/*/bin/node \
		"$HOME"/.fnm/node-versions/*/installation/bin/node \
		"$HOME"/.volta/tools/image/node/*/bin/node \
		"$HOME"/.cache/ms-playwright-go/*/node
	do
		[ -x "$candidate" ] || continue
		maj="$(node_major "$candidate")"
		if [ "$maj" -ge 20 ]; then
			score="$(node_version_score "$candidate")"
			if [ "$score" -gt "$BEST_SCORE" ]; then
				BEST_SCORE="$score"
				NODE_BIN="$candidate"
			fi
		fi
	done
fi

if [ -z "$NODE_BIN" ]; then
	echo "ERROR: Vite 8 requires Node.js >= 20.19, but no Node >= 20 binary was found." >&2
	echo "Checked PATH ($(command -v node 2>/dev/null || echo 'not found')), ~/.nvm, ~/.fnm, ~/.volta, and ~/.cache/ms-playwright-go." >&2
	exit 1
fi

exec "$NODE_BIN" "$@"
