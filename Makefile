.DEFAULT_GOAL := build
.PHONY: build hooks test check format comments comment-baseline run packages release publish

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

check: format comments
	cd engine && go vet ./...

format:
	@out=$$(gofmt -l engine) || exit 1; \
	[ -z "$$out" ] || { echo "$$out"; echo "not gofmt formatted, run 'gofmt -w engine'"; exit 1; } >&2

comments:
	cd engine && go run ./scripts/commentcheck

comment-baseline:
	@tmp=$$(mktemp engine/scripts/comment-baseline.XXXXXX) && \
	trap 'rm -f "$$tmp"' 0 && \
	(cd engine && go run ./scripts/commentcheck -print) > "$$tmp" && \
	mv "$$tmp" engine/scripts/comment-baseline

run:
	cd engine && go run ./cmd/dagda $(ARGS)

packages:
	node engine/scripts/build-npm.mjs

release:
	engine/scripts/release.sh $(TAG)

publish:
	engine/scripts/release.sh $(TAG) --publish
