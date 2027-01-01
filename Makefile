VERSION           := $(shell tr -d '[:space:]' < VERSION)
IMAGE_NAME        ?= mksimple
DOCKERHUB_USER    ?= rodrmigu
DOCKERHUB_REPO    ?= docker.io/$(DOCKERHUB_USER)/$(IMAGE_NAME)
PLATFORMS         ?= linux/amd64,linux/arm64
SERVER_SSH        ?= server
BUILDAH_ISOLATION ?= chroot

.PHONY: help version check-version bump build build-image build-multiarch test-server push-dockerhub push-dockerhub-readme tag clean

help: ## Show available targets
	@echo "mksimple v$(VERSION)"
	@echo ""
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}'

version: ## Show current project version and verify all files are in sync
	@echo "v$(VERSION)"
	@./scripts/set-version.sh --check

check-version: ## Verify VERSION, indexer/mksimple.py, and web/index.html match
	@./scripts/set-version.sh --check

bump: ## Bump version everywhere: make bump V=0.1.0-alpha.2
	@if [ -z "$(V)" ]; then \
		echo "Usage: make bump V=0.1.0-alpha.2" >&2; \
		exit 1; \
	fi
	@./scripts/set-version.sh "$(V)"

build: check-version ## Compile static Go binary (./mksimple) with embedded VERSION
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.Version=$(VERSION)" -o mksimple ./cmd/mksimple
	./mksimple --version

build-image: check-version ## Build local single-arch image with Buildah (mksimple:<VERSION> and :test)
	buildah bud \
		--isolation="$(BUILDAH_ISOLATION)" \
		-f deploy/Dockerfile \
		--build-arg APP_VERSION="$(VERSION)" \
		-t "$(IMAGE_NAME):$(VERSION)" \
		-t "$(IMAGE_NAME):test" \
		.

build-multiarch: check-version ## Build multi-arch Buildah manifest (linux/amd64,linux/arm64)
	-buildah manifest rm "localhost/$(IMAGE_NAME):$(VERSION)" 2>/dev/null || true
	buildah manifest create "localhost/$(IMAGE_NAME):$(VERSION)"
	buildah bud \
		--isolation="$(BUILDAH_ISOLATION)" \
		-f deploy/Dockerfile \
		--platform "$(PLATFORMS)" \
		--manifest "localhost/$(IMAGE_NAME):$(VERSION)" \
		--build-arg APP_VERSION="$(VERSION)" \
		.
	buildah manifest inspect "localhost/$(IMAGE_NAME):$(VERSION)"

test-server: build-image ## Stream mksimple:test from Debian to server via SSH and load into Docker
	buildah push -q "localhost/$(IMAGE_NAME):test" "docker-archive:/dev/stdout:$(IMAGE_NAME):test" | ssh "$(SERVER_SSH)" "docker load"
	@echo "Loaded $(IMAGE_NAME):test (v$(VERSION)) onto $(SERVER_SSH)."

push-dockerhub: build-multiarch ## Push multi-arch manifest + README to Docker Hub (exact version + rolling tag)
	@buildah login --get-login docker.io >/dev/null 2>&1 || { \
		echo "Error: not logged in to docker.io. Run 'buildah login docker.io' first." >&2; \
		exit 1; \
	}
	@echo "Pushing multi-arch manifest $(DOCKERHUB_REPO):$(VERSION)..."
	buildah manifest push --all "localhost/$(IMAGE_NAME):$(VERSION)" "docker://$(DOCKERHUB_REPO):$(VERSION)"
	@case "$(VERSION)" in \
		*-alpha*) \
			echo "Pushing rolling tag $(DOCKERHUB_REPO):alpha (skipping :latest)..."; \
			buildah manifest push --all "localhost/$(IMAGE_NAME):$(VERSION)" "docker://$(DOCKERHUB_REPO):alpha"; \
			echo "Done: pushed $(DOCKERHUB_REPO):$(VERSION) and $(DOCKERHUB_REPO):alpha"; \
			;; \
		*-beta*) \
			echo "Pushing rolling tag $(DOCKERHUB_REPO):beta (skipping :latest)..."; \
			buildah manifest push --all "localhost/$(IMAGE_NAME):$(VERSION)" "docker://$(DOCKERHUB_REPO):beta"; \
			echo "Done: pushed $(DOCKERHUB_REPO):$(VERSION) and $(DOCKERHUB_REPO):beta"; \
			;; \
		*-*) \
			echo "Pre-release tag $(VERSION) pushed without moving :latest."; \
			;; \
		*) \
			echo "Stable release detected — moving rolling tag $(DOCKERHUB_REPO):latest..."; \
			buildah manifest push --all "localhost/$(IMAGE_NAME):$(VERSION)" "docker://$(DOCKERHUB_REPO):latest"; \
			echo "Done: pushed $(DOCKERHUB_REPO):$(VERSION) and $(DOCKERHUB_REPO):latest"; \
			;; \
	esac
	@echo "Verify on Docker Hub: https://hub.docker.com/r/$(DOCKERHUB_USER)/$(IMAGE_NAME)/tags"
	@$(MAKE) push-dockerhub-readme

push-dockerhub-readme: ## Sync README.md (with GitHub image URLs) to Docker Hub Overview
	DOCKERHUB_USER="$(DOCKERHUB_USER)" IMAGE_NAME="$(IMAGE_NAME)" ./scripts/push-dockerhub-readme.sh

tag: check-version ## Create annotated git tag v<VERSION> (requires clean working tree)
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "Error: working tree is dirty. Commit your changes before tagging." >&2; \
		exit 1; \
	fi
	@if git rev-parse "v$(VERSION)" >/dev/null 2>&1; then \
		echo "Error: tag v$(VERSION) already exists." >&2; \
		exit 1; \
	fi
	git tag -a "v$(VERSION)" -m "Release v$(VERSION)"
	@echo "Created tag v$(VERSION). Push with:"
	@echo "  git push origin main v$(VERSION)"

clean: ## Remove local compiled binary
	rm -f mksimple
