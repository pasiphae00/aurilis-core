#!/bin/sh
# Runs a daemon for development, with its state in .dev/ at the top of the repository:
# nothing of yours in ~/.aurilis is touched. Talk to it with dev/aurilis.
#
#   dev/run.sh           on the stand-in model: no key, no network, no cost
#   dev/run.sh live      on the real model: needs ANTHROPIC_API_KEY or `ant auth login`
#
# The first run writes .dev/config.toml, with the example extension switched on. Edit it
# freely; delete .dev/ to start over.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
home="$root/.dev"
mkdir -p "$home"
chmod 700 "$home"

if [ ! -f "$home/config.toml" ]; then
  {
    echo '# Written by dev/run.sh. Yours to edit.'
    echo '[assistant]'
    echo 'name = "Aurilis (dev)"'
    if python=$(command -v python3); then
      echo
      echo '[extensions.jotter]'
      echo "command = [\"$python\", \"$root/examples/extension/jotter.py\"]"
      echo
      echo '[extensions.jotter.tools.read]   # reading asks nothing; adding still asks'
      echo 'acts = false'
      echo 'private = false'
      echo 'approval = "never"'
    fi
  } > "$home/config.toml"
  echo "dev: wrote $home/config.toml" >&2
fi

case "${1:-offline}" in
  offline) cmd=offline ;;
  live) cmd=run ;;
  *) echo "usage: dev/run.sh [offline|live]" >&2; exit 2 ;;
esac
(cd "$root" && go build -trimpath -o bin/ ./cmd/...)
echo "dev: starting ($cmd). In another terminal: dev/aurilis chat" >&2
AURILIS_HOME="$home" exec "$root/bin/aurilisd" "$cmd"
