#!/bin/zsh
# Builds and installs the app to ~/Applications, then relaunches it. Needs no Xcode.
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
open "$app"
echo "installed: $app"
