#!/usr/bin/env bash
# Runs install.sh against a scratch directory, with the system commands it calls replaced
# by stand-ins, and checks what it wrote. Needs no root and changes nothing outside the
# scratch directory. Linux, bash 4.4 or later.
#
#   deploy/install_test.sh DIR     DIR holds a Linux aurilisd, as `make dist` builds it
set -euo pipefail

dist="$(cd "${1:?usage: install_test.sh DIR-with-aurilisd}" && pwd)"
deploy="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT

# What install.sh installs from: the real daemon (so `aurilisd check` really reads the
# configuration it wrote) and a stand-in client.
mkdir -p "$work/src" "$work/shims" "$work/root/etc/systemd/system" "$work/root/usr/local/bin"
cp "$dist/aurilisd" "$deploy/install.sh" "$deploy/aurilisd@.service" "$work/src/"
printf '#!/bin/sh\necho "https://stand-in/signin?t=x"\n' > "$work/src/aurilis"
chmod +x "$work/src/aurilis"

# Stand-ins for what needs root or systemd. `install` drops ownership; the rest succeed.
shim() { printf '#!/usr/bin/env bash\n%s\n' "$2" > "$work/shims/$1"; chmod +x "$work/shims/$1"; }
shim id 'case "$*" in -u) echo 0 ;; "-u caddy") echo 994 ;; "-u nobody-here") exit 1 ;; *) exec /usr/bin/id "$@" ;; esac'
shim getent 'exit 0'
shim useradd 'exit 0'
shim systemctl 'exit 0'
shim sleep 'exit 0'
shim timedatectl 'echo Etc/UTC'
shim setpriv 'while [ "${1#--}" != "$1" ]; do case "$1" in --reuid|--regid) shift 2 ;; *) shift ;; esac; done; exec "$@"'
shim install 'args=(); while [ $# -gt 0 ]; do case "$1" in -o|-g) shift 2 ;; *) args+=("$1"); shift ;; esac; done; exec /usr/bin/install "${args[@]}"'

fails=0
run() { env PATH="$work/shims:$PATH" AURILIS_INSTALL_ROOT="$work/root" SUDO_UID=1000 "$work/src/install.sh" "$@"; }
want() { grep -qF -- "$2" "$1" || { echo "FAIL: $1 lacks: $2"; fails=$((fails + 1)); }; }
wantnot() { ! grep -qF -- "$2" "$1" || { echo "FAIL: $1 has: $2"; fails=$((fails + 1)); }; }
refused() { if run "$@" >/dev/null 2>&1; then echo "FAIL: accepted: $*"; fails=$((fails + 1)); fi; }

echo 'OTHER=1' > "$work/env"; echo 'ANTHROPIC_API_KEY=k-test' >> "$work/env"

# Behind a reverse proxy, with every option.
run --instance ada --url https://ada.example.com/ --proxy-user caddy --tailscale-login 'a@example.com' \
  --tailscale-login 'b@example.com' --name 'Ada "the" Bot' --timezone Europe/Paris \
  --jurisdiction 'France' --allow-uid 1001 --allow-uid 1002 --env-from "$work/env" > "$work/out"
c="$work/root/etc/aurilis-ada/config.toml"
want "$c" 'name = "Ada \"the\" Bot"'
want "$c" 'timezone = "Europe/Paris"'
want "$c" 'jurisdiction = "France"'
want "$c" 'socket = "/run/aurilis-ada/control.sock"'
want "$c" 'allow_uids = [1001,1002]'
want "$c" 'url = "https://ada.example.com"'
want "$c" 'listen = "unix:/run/aurilis-ada/http.sock"'
want "$c" 'proxy_uid = 994'
want "$c" 'allow_logins = ["a@example.com", "b@example.com"]'
want "$work/root/etc/aurilis-ada/env" 'ANTHROPIC_API_KEY=k-test'
wantnot "$work/root/etc/aurilis-ada/env" 'OTHER'
want "$work/out" 'https://stand-in/signin?t=x'
want "$work/out" '/run/aurilis-ada/http.sock'
[ -x "$work/root/usr/local/bin/aurilisd" ] && [ -f "$work/root/etc/systemd/system/aurilisd@.service" ] || { echo "FAIL: binaries or unit missing"; fails=$((fails + 1)); }

# Running it again keeps the configuration and the key.
cp "$c" "$work/before"
run --instance ada --url https://changed.example.com --listen 127.0.0.1:1 > /dev/null
cmp -s "$c" "$work/before" || { echo "FAIL: a second run changed the configuration"; fails=$((fails + 1)); }

# On an address, with defaults; and a second instance beside the first.
run --instance bo --url http://127.0.0.1:8788 > "$work/out"
c="$work/root/etc/aurilis-bo/config.toml"
want "$c" 'listen = "127.0.0.1:8788"'
want "$c" 'allow_uids = [1000]'
want "$c" 'timezone = "Etc/UTC"'
wantnot "$c" 'proxy_uid'
wantnot "$c" 'allow_logins'
want "$work/out" 'created an empty'

# No web surface at all.
run --instance cy > "$work/out"
wantnot "$work/root/etc/aurilis-cy/config.toml" '[http]'
wantnot "$work/out" 'signin'

# What it refuses, before writing anything.
refused --instance 'Bad Name'
refused --instance ../etc
refused --instance d1 --proxy-user caddy
refused --instance d2 --url https://x.example.com --proxy-user caddy --listen 127.0.0.1:1
refused --instance d3 --url https://x.example.com --proxy-user nobody-here
refused --instance d4 --allow-uid root
refused --instance d5 --env-from "$work/out"
refused --instance d6 --url 'not a url'
refused --bogus x
for d in d1 d2 d3 d4; do
  [ ! -e "$work/root/etc/aurilis-$d/config.toml" ] || { echo "FAIL: $d left a configuration behind"; fails=$((fails + 1)); }
done

[ "$fails" -eq 0 ] && echo "install_test: ok" || { echo "install_test: $fails failed"; exit 1; }
