#!/usr/bin/env bash
# Installs or upgrades one Aurilis instance as a systemd service on a Linux machine.
# An instance is one owner's assistant: its own user, state, configuration and key
# (RFC 0010). Run it again with another --instance to host another person.
#
# Run as root from a directory holding aurilisd, aurilis and aurilisd@.service:
#
#   sudo ./install.sh [--instance NAME] [options]
#
# Options, used only when the instance has no configuration yet:
#   --url URL            how the owner will reach the web pages, https://aurilis.example.com.
#                        Without it the instance has no web surface, only the local CLI.
#   --proxy-user USER    the reverse proxy's user (caddy, www-data): serve it on a unix
#                        socket, /run/aurilis-NAME/http.sock, that only that user may use
#   --listen ADDR        or listen on an address instead: 127.0.0.1:8788
#   --tailscale-login L  also require callers to be this Tailscale login (repeatable)
#   --name NAME          what the assistant calls itself (default Aurilis)
#   --timezone TZ        the owner's time zone, as an IANA name (default: this machine's)
#   --jurisdiction TEXT  the law the policy guard assumes: "New York, United States"
#   --allow-uid UID      a local user who may use the CLI as the owner (repeatable;
#                        default: whoever ran sudo)
#   --env-from FILE      take ANTHROPIC_API_KEY from this env file
#
# An existing configuration and key are never replaced, and state is never touched: to
# upgrade, run it again with just --instance.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
die() { echo "install.sh: $*" >&2; exit 1; }
# quote prints a TOML basic string.
quote() { local s=${1//\\/\\\\}; printf '"%s"' "${s//\"/\\\"}"; }

instance=main url="" proxy_user="" listen="" assistant=Aurilis timezone="" jurisdiction="" env_from=""
logins=() uids=()
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || die "$1 needs a value"
  case "$1" in
    --instance) instance=$2 ;;
    --url) url=${2%/} ;;
    --proxy-user) proxy_user=$2 ;;
    --listen) listen=$2 ;;
    --tailscale-login) logins+=("$2") ;;
    --name) assistant=$2 ;;
    --timezone) timezone=$2 ;;
    --jurisdiction) jurisdiction=$2 ;;
    --allow-uid) uids+=("$2") ;;
    --env-from) env_from=$2 ;;
    *) die "unknown option $1" ;;
  esac
  shift 2
done

[ "$(id -u)" -eq 0 ] || die "run as root"
[[ $instance =~ ^[a-z][a-z0-9-]{0,23}$ ]] || die "an instance name is lowercase letters, digits and dashes"
for f in aurilisd aurilis aurilisd@.service; do
  [ -f "$here/$f" ] || die "$here/$f is missing"
done

# AURILIS_INSTALL_ROOT puts every file under a directory instead of /, for
# deploy/install_test.sh. The paths written into the configuration are the real ones.
root=${AURILIS_INSTALL_ROOT:-}
user="aurilis-$instance" etc="$root/etc/aurilis-$instance" run="/run/aurilis-$instance"
bin="$root/usr/local/bin" units="$root/etc/systemd/system"

if ! getent passwd "$user" >/dev/null; then
  useradd --system --user-group --home-dir "/var/lib/$user" --no-create-home --shell /usr/sbin/nologin "$user"
  echo "created user $user"
fi

# Readable by the instance, writable only by root.
install -d -m 0750 -o root -g "$user" "$etc"

if [ ! -e "$etc/config.toml" ]; then
  [ -z "$proxy_user" ] || [ -z "$listen" ] || die "give --proxy-user or --listen, not both"
  [ -z "$url" ] && { [ -z "$proxy_user$listen" ] || die "--proxy-user and --listen need --url"; }
  [ -z "$proxy_user" ] || id -u "$proxy_user" >/dev/null 2>&1 || die "no user $proxy_user"
  [ -n "$timezone" ] || timezone=$(timedatectl show -p Timezone --value 2>/dev/null || echo UTC)
  [ ${#uids[@]} -gt 0 ] || { [ -z "${SUDO_UID:-}" ] || uids=("$SUDO_UID"); }
  for u in "${uids[@]}"; do [[ $u =~ ^[0-9]+$ ]] || die "--allow-uid needs a number"; done
  tmp=$(mktemp)
  {
    echo "# Aurilis instance \"$instance\". Every setting: config.example.toml in the repository."
    echo
    echo "[assistant]"
    echo "name = $(quote "$assistant")"
    echo "timezone = $(quote "$timezone")"
    if [ -n "$jurisdiction" ]; then
      echo
      echo "[guard.policy]"
      echo "jurisdiction = $(quote "$jurisdiction")"
    fi
    echo
    echo "[control]"
    echo "socket = \"$run/control.sock\""
    if [ ${#uids[@]} -gt 0 ]; then echo "allow_uids = [$(IFS=,; echo "${uids[*]}")]"; fi
    if [ -n "$url" ]; then
      echo
      echo "[http]"
      echo "url = $(quote "$url")"
      if [ -n "$proxy_user" ]; then
        echo "listen = \"unix:$run/http.sock\""
        echo "proxy_uid = $(id -u "$proxy_user")"
      else
        echo "listen = $(quote "${listen:-127.0.0.1:8788}")"
      fi
      if [ ${#logins[@]} -gt 0 ]; then
        printf 'allow_logins = ['
        sep=""
        for l in "${logins[@]}"; do printf '%s%s' "$sep" "$(quote "$l")"; sep=", "; done
        echo "]"
      fi
    fi
  } > "$tmp"
  install -m 0640 -o root -g "$user" "$tmp" "$etc/config.toml"
  rm -f "$tmp"
  fresh=1
  echo "wrote $etc/config.toml"
fi

if [ ! -e "$etc/env" ]; then
  tmp=$(mktemp)
  if [ -n "$env_from" ]; then
    grep -m1 '^ANTHROPIC_API_KEY=' "$env_from" > "$tmp" || { rm -f "$tmp"; die "no ANTHROPIC_API_KEY line in $env_from"; }
    echo "took the API key from $env_from"
  else
    echo "created an empty $etc/env: add ANTHROPIC_API_KEY=... and run this again"
  fi
  install -m 0640 -o root -g "$user" "$tmp" "$etc/env"
  rm -f "$tmp"
fi

install -m 0755 "$here/aurilisd" "$here/aurilis" "$bin/"
# The web pages as a program of their own (RFC 0008). Installed, not started: an instance
# serves its pages from the daemon unless the operator runs this instead.
if [ -f "$here/aurilis-web" ]; then
  install -m 0755 "$here/aurilis-web" "$bin/"
fi
# The extensions shipped with Aurilis. None is on until an instance's configuration says so.
if [ -d "$here/extensions" ]; then
  install -d -m 0755 "$root/usr/local/lib/aurilis"
  install -m 0644 "$here"/extensions/*.py "$root/usr/local/lib/aurilis/"
fi

# Refuse to start a daemon whose configuration is wrong.
as_instance() { setpriv --reuid "$user" --regid "$user" --clear-groups "$@"; }
if ! AURILIS_HOME="/var/lib/$user" AURILIS_CONFIG="$etc/config.toml" as_instance "$bin/aurilisd" check; then
  # A configuration this run wrote from bad options is taken back, so the next run can
  # write a good one. One that was already there is the operator's to fix.
  [ -z "${fresh:-}" ] || rm -f "$etc/config.toml"
  die "the configuration is wrong; nothing was started"
fi

install -m 0644 "$here/aurilisd@.service" "$units/aurilisd@.service"
systemctl daemon-reload
systemctl enable "aurilisd@$instance" >/dev/null
systemctl restart "aurilisd@$instance"
sleep 2
systemctl is-active --quiet "aurilisd@$instance" || { systemctl --no-pager --lines=15 status "aurilisd@$instance" || true; die "the service didn't start"; }
echo "aurilisd@$instance is running"

if grep -q '^\[http\]' "$etc/config.toml"; then
  echo
  echo "To sign in a browser, open this link (it works once, for ten minutes):"
  as_instance "$bin/aurilis" --instance "$instance" web link "first device" | head -1
  echo "Later: aurilis --instance $instance web link"
  if grep -q '^listen = "unix:' "$etc/config.toml"; then
    echo "Point your reverse proxy at $run/http.sock (deploy/Caddyfile.example)."
  fi
fi
