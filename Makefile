.DEFAULT_GOAL := build
.PHONY: build hooks test check run packages release publish

# static like the release builds: a cgo binary pays for the dynamic loader on
# every run, which shows on statusline
build: hooks
	cd engine && CGO_ENABLED=0 go build -trimpath -o ../dist/ ./cmd/dagda ./cmd/dagda-statusline

# the default goal runs this so a fresh clone gets the pre-commit hook. a
# source archive without .git skips it
hooks:
	@git rev-parse --git-dir >/dev/null 2>&1 && git config core.hooksPath .githooks || true

test:
	cd engine && go test ./...

check:
	cd engine && go vet ./...

run:
	cd engine && go run ./cmd/dagda $(ARGS)

packages:
	node engine/scripts/build-npm.mjs

# make release TAG=v0.1.0 builds archives and checksums into dist/release
release:
	engine/scripts/release.sh $(TAG)

# make publish TAG=v0.1.0 also uploads them; push the tag first
publish:
	engine/scripts/release.sh $(TAG) --publish
