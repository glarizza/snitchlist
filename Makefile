BINARY := snitchlist
PKG := ./cmd/$(BINARY)

# --- Version stamping. The human source of truth is VERSION (just the number;
# the `v` prefix is prepended at release-tag time). Build injects it plus
# commit + branch + build date via -X into internal/version.
# Design doc: ai-specs/20261212-snitchlist-versioning.md
VERSION_FILE := VERSION
VERSION    ?= $(shell cat $(VERSION_FILE) 2>/dev/null | tr -d '\n' || echo 0.0.0)
GITCOMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
GITBRANCH   ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)
BUILDDATE   ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG_VERSION := github.com/glarizza/snitchlist/internal/version
BUILDMODE   ?= dev
LDFLAGS     := -s -w \
               -X $(PKG_VERSION).Version=$(VERSION) \
               -X $(PKG_VERSION).GitCommit=$(GITCOMMIT) \
               -X $(PKG_VERSION).GitBranch=$(GITBRANCH) \
               -X $(PKG_VERSION).BuildDate=$(BUILDDATE) \
               -X $(PKG_VERSION).Build=$(BUILDMODE)

.PHONY: test lint vuln build docker-test docker-build dev run clean version-patch version-minor version-major help

help: ## list targets
	@echo "Targets:"
	@echo "  make build          Stamped local build (bin/$(BINARY): VERSION+commit+branch+date, mode dev)"
	@echo "  make docker-build   Stamped image, tagged $(BINARY):local AND $(BINARY):v$(VERSION) (the immutable artifact)"
	@echo "  make dev            Build + start the local dev container, stamped from the working tree"
	@echo "  make test           go vet + race tests"
	@echo "  make vuln           govulncheck"
	@echo "  make version-patch  Bump VERSION patch (0.1.0 -> 0.1.1)"
	@echo "  make version-minor  Bump VERSION minor (0.1.0 -> 0.2.0)"
	@echo "  make version-major  Bump VERSION major (0.1.0 -> 1.0.0)"

test: ## go vet + race tests (no external services needed)
	go vet ./...
	go test -race ./...

lint: ## staticcheck if available, else skip
	@if command -v staticcheck >/dev/null 2>&1; then \
		staticcheck ./...; \
	else \
		echo "staticcheck not installed; skipping (go vet already ran in make test)"; \
	fi

vuln: ## govulncheck (fetches the tool on first run; needs network)
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

build: ## stamped local binary into bin/ (version + commit + branch + date, mode dev)
	mkdir -p bin
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) $(PKG)

docker-test: ## run the full suite inside the golang builder container
	docker compose run --rm test

docker-build: ## stamped runtime image; tags :local AND :v$(VERSION) (immutable artifact)
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg GITCOMMIT=$(GITCOMMIT) \
		--build-arg GITBRANCH=$(GITBRANCH) \
		--build-arg BUILDDATE=$(BUILDDATE) \
		--build-arg BUILD=$(BUILDMODE) \
		-t $(BINARY):local \
		-t $(BINARY):v$(VERSION) \
		.

run: ## run locally against .env (needs SEERR_URL + SEERR_API_KEY)
	set -a; . ./.env; set +a; go run $(PKG)

dev: ## build + start the local dev container, stamped from the working tree
	@VERSION=$(VERSION) GITCOMMIT=$(GITCOMMIT) GITBRANCH=$(GITBRANCH) \
	BUILDDATE=$(BUILDDATE) BUILD=$(BUILDMODE) \
	docker compose up -d --build app
	@echo "dev container up on :8080 — stamped $(VERSION) $(GITCOMMIT) $(GITBRANCH)"

clean:
	rm -rf bin/ data/

# --- Version bumps. These rewrite VERSION in place; commit the change in the
# same commit as the code it reflects (semver discipline, spec §2.6).

version-patch: ## bump patch (0.1.0 -> 0.1.1)
	@current=$$(cat $(VERSION_FILE) | tr -d '\n'); \
	major=$$(echo $$current | cut -d. -f1); \
	minor=$$(echo $$current | cut -d. -f2); \
	patch=$$(echo $$current | cut -d. -f3); \
	new_patch=$$((patch + 1)); \
	new_version="$$major.$$minor.$$new_patch"; \
	echo "Bumping version: $$current -> $$new_version"; \
	echo $$new_version > $(VERSION_FILE); \
	echo "Version updated to $$new_version — commit it with the change"

version-minor: ## bump minor (0.1.0 -> 0.2.0)
	@current=$$(cat $(VERSION_FILE) | tr -d '\n'); \
	major=$$(echo $$current | cut -d. -f1); \
	minor=$$(echo $$current | cut -d. -f2); \
	new_minor=$$((minor + 1)); \
	new_version="$$major.$$new_minor.0"; \
	echo "Bumping version: $$current -> $$new_version"; \
	echo $$new_version > $(VERSION_FILE); \
	echo "Version updated to $$new_version — commit it with the change"

version-major: ## bump major (0.1.0 -> 1.0.0)
	@current=$$(cat $(VERSION_FILE) | tr -d '\n'); \
	major=$$(echo $$current | cut -d. -f1); \
	new_major=$$((major + 1)); \
	new_version="$$new_major.0.0"; \
	echo "Bumping version: $$current -> $$new_version"; \
	echo $$new_version > $(VERSION_FILE); \
	echo "Version updated to $$new_version — commit it with the change"