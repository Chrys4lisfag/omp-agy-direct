#!/bin/sh
# Installs (or updates) the agy-direct oh-my-pi extension.
#
#   curl -fsSL https://raw.githubusercontent.com/Chrys4lisfag/omp-agy-direct/main/install.sh | sh
#   ./install.sh [--agent-dir <dir>]        # from a clone: copies ./extension
#
# Target: <agent dir>/extensions/agy-direct, where <agent dir> is --agent-dir,
# else $AGY_DIRECT_AGENT_DIR, else $PI_CODING_AGENT_DIR, else ~/.omp/agent.
set -eu

REPO="Chrys4lisfag/omp-agy-direct"
REF="${AGY_DIRECT_REF:-main}"
MIN_OMP="19.2.1"
FILES="package.json index.ts constants.ts models.ts oauth.ts relay.ts transport.ts usage.ts"

agent_dir=""
while [ $# -gt 0 ]; do
	case "$1" in
	--agent-dir) agent_dir="$2"; shift 2 ;;
	--agent-dir=*) agent_dir="${1#--agent-dir=}"; shift ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done
if [ -z "$agent_dir" ]; then
	agent_dir="${AGY_DIRECT_AGENT_DIR:-${PI_CODING_AGENT_DIR:-$HOME/${PI_CONFIG_DIR:-.omp}/agent}}"
fi

# Run from a clone, or piped into sh ($0 is then the shell, not this file).
local_source=""
case "$0" in
*install.sh)
	script_dir=$(cd "$(dirname "$0")" && pwd)
	[ -f "$script_dir/extension/index.ts" ] && local_source="$script_dir/extension"
	;;
esac

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -q "$1" -O "$2"
	else
		echo "need curl or wget" >&2
		exit 1
	fi
}

target="$agent_dir/extensions/agy-direct"
staging="$target.new"
rm -rf "$staging"
mkdir -p "$staging"
trap 'rm -rf "$staging"' EXIT

if [ -n "$local_source" ]; then
	echo "Copying extension from $local_source"
	for f in $FILES; do cp "$local_source/$f" "$staging/$f"; done
else
	base="https://raw.githubusercontent.com/$REPO/$REF/extension"
	echo "Downloading extension from $base"
	for f in $FILES; do fetch "$base/$f" "$staging/$f"; done
fi
rm -rf "$target"
mv "$staging" "$target"
trap - EXIT
echo "Installed agy-direct into $target"

version_ge() {
	# version_ge A B: true when A >= B (dotted numeric).
	[ "$(printf '%s\n%s\n' "$2" "$1" | sort -t. -k1,1n -k2,2n -k3,3n | head -n1)" = "$2" ]
}

if command -v omp >/dev/null 2>&1; then
	version=$(omp --version 2>/dev/null | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+' | head -n1 || true)
	if [ -n "$version" ]; then
		echo "Found omp $version at $(command -v omp)"
		version_ge "$version" "$MIN_OMP" || echo "WARNING: omp $version is older than $MIN_OMP; run 'omp update' first." >&2
	else
		echo "WARNING: could not read the omp version." >&2
	fi
else
	echo "WARNING: omp is not on PATH. Install oh-my-pi $MIN_OMP or newer: https://github.com/can1357/oh-my-pi" >&2
fi

cat <<'EOF'

Next steps:
  1. Restart omp (quit every running omp session).
  2. Type /login and pick 'Antigravity direct (Gemini, Claude, GPT-OSS)'.
  3. Open the link, sign in with Google, copy the code shown and paste it into omp.
  4. Pick a model with /model (e.g. agy-direct/gemini-4-neon).
The relay (agynative) is downloaded on first use into ~/.omp/agy-direct/bin.
EOF
