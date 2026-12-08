#!/usr/bin/env bash
# Installs or upgrades the Aurilis daemon as a systemd service on this Linux machine.
# Run as root, from a directory holding: aurilisd, aurilis, aurilisd.service and, for a
# first install, config.toml.
#
#   sudo ./install.sh [--env-from FILE]
#
# --env-from FILE   on a first install, take ANTHROPIC_API_KEY from this env file
#
# It never replaces an existing /etc/aurilis/config.toml or /etc/aurilis/env, and it
# doesn't touch /var/lib/aurilis. Running it again upgrades the binaries and restarts.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
env_from=""
while [ $# -gt 0 ]; do
  case "$1" in
    --env-from) env_from="${2:?--env-from needs a file}"; shift 2 ;;
    *) echo "install.sh: unknown option $1" >&2; exit 2 ;;
  esac
done
[ "$(id -u)" -eq 0 ] || { echo "install.sh: run as root" >&2; exit 1; }
for f in aurilisd aurilis aurilisd.service; do
  [ -f "$here/$f" ] || { echo "install.sh: $here/$f is missing" >&2; exit 1; }
done

if ! getent passwd aurilis >/dev/null; then
  useradd --system --user-group --home-dir /var/lib/aurilis --no-create-home --shell /usr/sbin/nologin aurilis
  echo "created user aurilis"
fi

# Readable by the daemon, writable only by root.
install -d -m 0750 -o root -g aurilis /etc/aurilis
if [ ! -e /etc/aurilis/config.toml ]; then
  [ -f "$here/config.toml" ] || { echo "install.sh: first install needs $here/config.toml" >&2; exit 1; }
  install -m 0640 -o root -g aurilis "$here/config.toml" /etc/aurilis/config.toml
  echo "installed /etc/aurilis/config.toml"
fi
if [ ! -e /etc/aurilis/env ]; then
  umask 077
  if [ -n "$env_from" ]; then
    grep -m1 '^ANTHROPIC_API_KEY=' "$env_from" > /etc/aurilis/env \
      || { rm -f /etc/aurilis/env; echo "install.sh: no ANTHROPIC_API_KEY line in $env_from" >&2; exit 1; }
    echo "took the API key from $env_from"
  else
    : > /etc/aurilis/env
    echo "created an empty /etc/aurilis/env: add ANTHROPIC_API_KEY=... and restart"
  fi
  chown root:aurilis /etc/aurilis/env
  chmod 0640 /etc/aurilis/env
fi

install -m 0755 "$here/aurilisd" "$here/aurilis" /usr/local/bin/

# Refuse to start a daemon whose configuration is wrong.
AURILIS_HOME=/var/lib/aurilis AURILIS_CONFIG=/etc/aurilis/config.toml \
  setpriv --reuid aurilis --regid aurilis --clear-groups /usr/local/bin/aurilisd check

install -m 0644 "$here/aurilisd.service" /etc/systemd/system/aurilisd.service
systemctl daemon-reload
systemctl enable aurilisd >/dev/null
systemctl restart aurilisd
sleep 2
systemctl --no-pager --lines=8 status aurilisd || true
