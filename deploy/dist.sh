#!/usr/bin/env bash
# Builds release tarballs for Linux servers into dist/: the binaries, the service unit,
# the installer and the examples. Run from anywhere; needs only Go.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

version=$(sed -n 's/^const Version = "\(.*\)"/\1/p' internal/buildinfo/buildinfo.go)
for arch in amd64 arm64; do
  name="aurilis-$version-linux-$arch"
  mkdir -p "dist/$name"
  GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -trimpath -o "dist/$name/" ./cmd/...
  mkdir -p "dist/$name/extensions"
  cp extensions/mail/mail.py "dist/$name/extensions/"
  cp LICENSE NOTICE DISCLAIMER.md "dist/$name/"
  cp deploy/install.sh "deploy/aurilisd@.service" deploy/Caddyfile.example config.example.toml examples/extension/jotter.py "dist/$name/"
  # Without these, a tarball made on a Mac carries attributes Linux tar warns about.
  COPYFILE_DISABLE=1 tar --no-xattrs -C dist -czf "dist/$name.tar.gz" "$name"
  echo "dist/$name.tar.gz"
done
