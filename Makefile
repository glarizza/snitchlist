BINARY := seerr-guess-who
PKG := ./cmd/$(BINARY)

.PHONY: test lint vuln build docker-test docker-build run clean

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

build: ## local binary into bin/
	go build -trimpath -o bin/$(BINARY) $(PKG)

docker-test: ## run the full suite inside the golang builder container
	docker compose run --rm test

docker-build: ## build the runtime image
	docker build -t $(BINARY):local .

run: ## run locally against .env (needs SEERR_URL + SEERR_API_KEY)
	set -a; . ./.env; set +a; go run $(PKG)

clean:
	rm -rf bin/ data/