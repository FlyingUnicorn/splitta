# Local settings, e.g. the Fortnox client secret. Copy .env.example to .env.
-include .env
export

.PHONY: help generate dev backend frontend test build

help: ## List targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

generate: ## Regenerate Go and TypeScript from api/openapi.yaml
	cd backend && go generate ./...
	cd frontend && npm run generate

dev: ## Run backend and frontend; Ctrl-C stops both
	@trap 'kill 0' EXIT; \
	$(MAKE) --no-print-directory backend & \
	$(MAKE) --no-print-directory frontend & \
	wait

backend: ## Run the API on SPLITTA_ADDR
	cd backend && go run ./cmd/splitta

frontend: ## Run the frontend on SPLITTA_APP_URL's port, proxying /api, /auth and /fnx to the backend
	cd frontend && npm run dev

test: ## Go vet and tests, and the frontend type check and lint
	cd backend && go vet ./... && go test -race ./...
	cd frontend && npm run typecheck && npm run lint

build: ## Build the backend binary and the frontend
	cd backend && go build -o bin/splitta ./cmd/splitta
	cd frontend && npm run build
