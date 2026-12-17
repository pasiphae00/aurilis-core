#!/bin/zsh
# Builds and installs the app to ~/Applications, then relaunches it. Needs no Xcode.
# With AURILIS_HOME set, the app is opened on the daemon whose state is there.
# Signs with $AURILIS_SIGN_IDENTITY if set, else ad hoc (fine for the machine it was built on).
set -euo pipefail
cd "${0:A:h}/.."

swift run -q kitcheck
swift build -c release -q --product AurilisDash

app="$HOME/Applications/Aurilis.app"
pkill -x AurilisDash 2>/dev/null || true
mkdir -p "$app/Contents/MacOS"
cp "$(swift build -c release --show-bin-path)/AurilisDash" "$app/Contents/MacOS/"
cp Resources/Info.plist "$app/Contents/Info.plist"
codesign --force --options runtime --sign "${AURILIS_SIGN_IDENTITY:--}" "$app"
# An app opened from the Finder gets none of the shell's settings, so the one that says
# which daemon to talk to is handed over here (`make dev-dash` sets it).
open ${AURILIS_HOME:+--env} ${AURILIS_HOME:+AURILIS_HOME=$AURILIS_HOME} "$app"
echo "installed: $app"
