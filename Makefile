# Aurilis. `make` builds, `make check` is what must pass before a commit.

.PHONY: build check test fmt dev dev-dash dash dist install clean

build:
	go build -trimpath -o bin/ ./cmd/...

check: fmt
	go vet ./...
	go test -race -count=1 ./...

test:
	go test ./...

fmt:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w on the files above"; exit 1; }

# A daemon for development, with its state in .dev/ and a stand-in for the model.
# `make dev MODEL=live` uses the real one, with the key from .env. Talk to it with dev/aurilis.
dev:
	./dev/run.sh $(or $(MODEL),offline)

# The macOS app. Needs the Swift toolchain (Command Line Tools is enough).
dash:
	cd apps/dash && swift run -q kitcheck && swift build -c release

# Installs the macOS app and opens it on the development daemon in .dev/, not on your own.
dev-dash:
	AURILIS_HOME="$(CURDIR)/.dev" apps/dash/scripts/install.sh

# Tarballs for a Linux server: binaries, the unit, the installer and the examples.
dist:
	./deploy/dist.sh

install: build
	install -m 0755 bin/aurilisd bin/aurilis $${PREFIX:-$$HOME/.local}/bin/

clean:
	go clean ./...
	rm -f bin/aurilisd bin/aurilis
	cd apps/dash && swift package clean
