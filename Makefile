.PHONY: all deps prepare-go-work build build-server build-server-local build-server-dev build-ext install package publish publish-marketplace publish-open-vsx publish-all release clean test test-server test-server-dev test-editor-latency pin-parser-checklist

BINARY_NAME := phpstrom
BIN_DIR     := bin
SERVER_DIR  := server
MCP_DIR ?= mcp
GO          := go
NPM         := npm
MAKE_CMD    := $(MAKE)
VERSION_BUMP ?= patch
GOFLAGS     :=
TARGETS     := darwin-arm64 darwin-x64 linux-arm64 linux-x64 win32-arm64 win32-x64
CACHE_DIR   := .cache
LOCAL_TUSK_DIR ?= ../tusk
GO_WORK_FILE    := $(abspath $(CACHE_DIR)/phpstrom.build.work)

# Detect OS for binary extension
ifeq ($(OS),Windows_NT)
    BINARY := $(BIN_DIR)/$(BINARY_NAME).exe
else
    BINARY := $(BIN_DIR)/$(BINARY_NAME)
endif

# VSIX package name
VSIX := $(shell node -p "require('./package.json').name + '-' + require('./package.json').version + '.vsix'" 2>/dev/null || echo "phpstrom-0.1.0.vsix")

all: build

## deps: install Node.js dependencies when node_modules is missing
deps:
	@if [ ! -d node_modules ]; then \
		echo "==> Installing Node.js dependencies..."; \
		$(NPM) ci; \
	fi

## build: compile Go server + webpack-bundled extension client
build: build-server build-ext

## prepare-go-work: generate a temporary Go workspace for local sibling-Tusk development
## (normal targets use server/go.mod; this opts into the local checkout)
prepare-go-work:
	@if [ ! -f "$(LOCAL_TUSK_DIR)/go.mod" ]; then \
		echo "ERROR: local parser module not found at $(LOCAL_TUSK_DIR)."; \
		exit 1; \
	fi
	@mkdir -p $(CACHE_DIR)
	@printf 'go 1.27.0\n\ntoolchain go1.27.5\n\nuse (\n\t%s\n\t%s\n)\n' "$(abspath $(SERVER_DIR))" "$(abspath $(LOCAL_TUSK_DIR))" > "$(GO_WORK_FILE)"

## pin-parser-checklist: print steps to bump server/go.mod after tusk+syntax is pushed
pin-parser-checklist:
	@echo "==> tusk pin checklist (do NOT invent a fake remote commit)"
	@echo "    Current pin in server/go.mod should track the Tusk repository main branch (syntax/ + ReferencesAt)."
	@echo "    1. Confirm origin/main of $(LOCAL_TUSK_DIR) contains the syntax/ package."
	@echo "    2. Note the real pushed commit SHA (git -C $(LOCAL_TUSK_DIR) rev-parse origin/main)."
	@echo "    3. cd $(SERVER_DIR) && GOWORK=off go get github.com/ayanozturk/tusk@<SHA>"
	@echo "    4. cd $(SERVER_DIR) && GOWORK=off go mod tidy"
	@echo "    5. Validate: make test-server   # GOWORK=off against the new pin"
	@echo "    Sibling override: make test-server-dev / build-server-dev (GOWORK → local checkout)."

# Go mod files may use a single require directive or a grouped require block.
define tusk_pin
awk '$$1 == "require" && $$2 == "(" { in_require = 1; next } \
     in_require && $$1 == ")" { in_require = 0; next } \
     $$1 == "require" && $$2 == "github.com/ayanozturk/tusk" { print $$3; exit } \
     in_require && $$1 == "github.com/ayanozturk/tusk" { print $$2; exit }' "$(1)"
endef

## build-server: compile the Go language server binaries for all marketplace targets
## Stage builds so a failed target cannot leave a mixed set of old and new binaries.
build-server:
	@echo "==> Building Go language server for all targets..."
	@mkdir -p $(BIN_DIR)
	@set -eu; \
	TOOLCHAIN=$$(awk '$$1 == "toolchain" { print $$2; exit }' "$(SERVER_DIR)/go.mod"); \
	MCP_TOOLCHAIN=$$(awk '$$1 == "toolchain" { print $$2; exit }' "$(MCP_DIR)/go.mod"); \
	if [ -z "$$TOOLCHAIN" ] || [ "$$TOOLCHAIN" != "$$MCP_TOOLCHAIN" ]; then \
		echo "ERROR: server and MCP must pin the same Go toolchain." >&2; exit 1; \
	fi; \
	TUSK_PIN=$$($(call tusk_pin,$(SERVER_DIR)/go.mod)); \
	MCP_TUSK_PIN=$$($(call tusk_pin,$(MCP_DIR)/go.mod)); \
	if [ -z "$$TUSK_PIN" ] || [ "$$TUSK_PIN" != "$$MCP_TUSK_PIN" ]; then \
		echo "ERROR: server and MCP must pin the same Tusk version." >&2; exit 1; \
	fi; \
	REVISION=""; \
	if [ "$${VERIFY_RELEASE_VCS:-0}" = "1" ]; then REVISION=$$(git rev-parse HEAD); fi; \
	export GOTOOLCHAIN="$$TOOLCHAIN"; \
	STAGING=$$(mktemp -d "$(abspath $(BIN_DIR))/.build-server.XXXXXX"); \
	trap 'rm -rf "$$STAGING"' 0; \
	for target in $(TARGETS); do \
		PLATFORM=$${target%-*}; \
		ARCH=$${target#*-}; \
		GOOS="$$PLATFORM"; \
		GOARCH="$$ARCH"; \
		if [ "$$GOOS" = "win32" ]; then GOOS="windows"; fi; \
		if [ "$$GOARCH" = "x64" ]; then GOARCH="amd64"; fi; \
		OUT_DIR="$(BIN_DIR)/$$PLATFORM-$$ARCH"; \
		OUT_NAME="$(BINARY_NAME)"; \
		if [ "$$GOOS" = "windows" ]; then OUT_NAME="$(BINARY_NAME).exe"; fi; \
		echo "    $$PLATFORM/$$ARCH -> $$OUT_DIR/$$OUT_NAME"; \
		mkdir -p "$$STAGING/$$target"; \
		OUT="$$STAGING/$$target/$$OUT_NAME"; \
		if ! (cd $(SERVER_DIR) && GOWORK=off GOOS="$$GOOS" GOARCH="$$GOARCH" $(GO) build $(GOFLAGS) -o "$$OUT" .); then \
			echo "ERROR: Go build failed for $$target." >&2; \
			exit 1; \
		fi; \
		MCP_OUT="$$STAGING/$$target/tusk-mcp"; \
		if [ "$$GOOS" = "windows" ]; then MCP_OUT="$$MCP_OUT.exe"; fi; \
		(cd "$(MCP_DIR)" && GOWORK=off CGO_ENABLED=0 GOOS="$$GOOS" GOARCH="$$GOARCH" $(GO) build -trimpath -ldflags="-s -w" -o "$$MCP_OUT" .); \
		if [ ! -s "$$MCP_OUT" ] || [ ! -f "$$OUT" ] || [ ! -s "$$OUT" ]; then \
			echo "ERROR: Go build produced no binary for $$target." >&2; \
			exit 1; \
		fi; \
		for binary in "$$OUT" "$$MCP_OUT"; do \
			GO="$(GO)" sh test/check-go-binary.sh "$$binary" "$$TOOLCHAIN" "$$GOOS" "$$GOARCH" "$$TUSK_PIN" "$$REVISION"; \
		done; \
	done; \
	for target in $(TARGETS); do \
		mkdir -p "$(BIN_DIR)/$$target"; \
		mv -f "$$STAGING/$$target/"* "$(BIN_DIR)/$$target/"; \
	done

## build-server-local: compile the host binary using the parser version pinned in server/go.mod
build-server-local:
	@echo "==> Building Go language server for the host platform..."
	@mkdir -p $(BIN_DIR)
	cd $(SERVER_DIR) && GOWORK=off $(GO) build $(GOFLAGS) -o ../$(BINARY) .
	@echo "    Binary: $(BINARY)"

## build-server-dev: compile the host binary against an explicit sibling parser checkout
build-server-dev: prepare-go-work
	@echo "==> Building Go language server against $(LOCAL_TUSK_DIR)..."
	@mkdir -p $(BIN_DIR)
	cd $(SERVER_DIR) && GOWORK="$(GO_WORK_FILE)" $(GO) build $(GOFLAGS) -o ../$(BINARY) .

## build-ext: bundle the extension client to dist/
build-ext: deps
	@echo "==> Bundling extension client to dist/..."
	npm run package

## install: build everything, package the VSIX, and install it in VS Code
## DEP0169 (url.parse) on --install-extension comes from the VS Code/Cursor `code`
## CLI gallery path (microsoft/vscode#319867, #301941), not our sources or vsce.
## Silence only that warning on the install child (not NODE_NO_WARNINGS=1).
install: build
	@echo "==> Packaging extension..."
	npx vsce package --no-dependencies -o $(VSIX)
	@echo "==> Installing extension in VS Code..."
	@CODE=$$(command -v code 2>/dev/null \
	  || ls "/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code" 2>/dev/null \
	  || ls "$$HOME/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code" 2>/dev/null); \
	  if [ -z "$$CODE" ]; then echo "ERROR: 'code' CLI not found. Open VS Code → Command Palette → 'Install code command in PATH', then re-run make install."; exit 1; fi; \
	  NODE_OPTIONS="$${NODE_OPTIONS:+$$NODE_OPTIONS }--disable-warning=DEP0169" \
	  "$$CODE" --install-extension $(VSIX)
	@echo "==> Done. Reload VS Code to activate the new version."

## release: bump the extension version, build and install it, then commit the version metadata
release:
	@set -eu; \
	case "$(VERSION_BUMP)" in \
		major|minor|patch|premajor|preminor|prepatch|prerelease) ;; \
		*) echo "ERROR: VERSION_BUMP must be one of major, minor, patch, premajor, preminor, prepatch, or prerelease."; exit 1 ;; \
	esac; \
	if ! git diff --quiet -- package.json package-lock.json || ! git diff --cached --quiet -- package.json package-lock.json; then \
		echo "ERROR: package.json or package-lock.json has uncommitted changes."; \
		exit 1; \
	fi; \
	OLD_VERSION=$$(node -p "require('./package.json').version"); \
	$(NPM) version "$(VERSION_BUMP)" --no-git-tag-version; \
	NEW_VERSION=$$(node -p "require('./package.json').version"); \
	$(MAKE_CMD) install; \
	git add package.json package-lock.json; \
	git diff --cached --check; \
	git commit -m "Bump extension version to $$NEW_VERSION"; \
	echo "==> Released $$OLD_VERSION -> $$NEW_VERSION"

## package: build + produce VSIX only (no install)
package: build deps
	@echo "==> Packaging extension..."
	npx vsce package --no-dependencies -o $(VSIX)
	@echo "    Package: $(VSIX)"

## publish: backwards-compatible alias for publishing to the VS Code Marketplace
publish: publish-marketplace

## publish-marketplace: build, package, and publish the VSIX to the VS Code Marketplace
publish-marketplace: package
	@if [ -z "$$VSCE_PAT" ]; then \
		echo "ERROR: VSCE_PAT is not set. Export your Marketplace token and re-run make publish-marketplace."; \
		exit 1; \
	fi
	@echo "==> Publishing extension to Marketplace..."
	npx vsce publish --packagePath $(VSIX)
	@echo "==> Published $(VSIX)"

## publish-open-vsx: build, package, and publish the VSIX to Open VSX
publish-open-vsx: package
	@if [ -z "$$OVSX_PAT" ]; then \
		echo "ERROR: OVSX_PAT is not set. Export your Open VSX token and re-run make publish-open-vsx."; \
		exit 1; \
	fi
	@echo "==> Publishing extension to Open VSX..."
	npx --yes ovsx@1.1.1 publish $(VSIX)
	@echo "==> Published $(VSIX)"

## publish-all: build one VSIX and publish that exact package to both registries
publish-all: package
	@if [ -z "$$VSCE_PAT" ] || [ -z "$$OVSX_PAT" ]; then \
		echo "ERROR: VSCE_PAT and OVSX_PAT must both be set before publishing."; \
		exit 1; \
	fi
	@echo "==> Publishing $(VSIX) to the VS Code Marketplace..."
	npx vsce publish --packagePath $(VSIX)
	@echo "==> Publishing $(VSIX) to Open VSX..."
	npx --yes ovsx@1.1.1 publish $(VSIX)
	@echo "==> Published $(VSIX) to both registries"

## test-server: run Go unit tests against the parser version pinned in server/go.mod
test-server:
	@echo "==> Running Go tests..."
	cd $(SERVER_DIR) && GOWORK=off $(GO) test ./...

## test-server-dev: run Go unit tests against an explicit sibling parser checkout
test-server-dev: prepare-go-work
	@echo "==> Running Go tests against $(LOCAL_TUSK_DIR)..."
	cd $(SERVER_DIR) && GOWORK="$(GO_WORK_FILE)" $(GO) test ./...

## test-editor-latency: run the process-cold and incremental synthetic editor trace gate
test-editor-latency:
	@echo "==> Running editor latency trace gate..."
	cd $(SERVER_DIR) && GOWORK=off $(GO) run ./cmd/benchmark-editor

## test-ext: run TypeScript/VS Code extension tests
test-ext:
	@echo "==> Running extension tests..."
	npm test

## test: run all tests
test: test-server test-ext

## clean: remove build artefacts
clean:
	@echo "==> Cleaning..."
	rm -f $(BINARY) $(BIN_DIR)/$(BINARY_NAME).exe *.vsix
	rm -rf $(BIN_DIR)/darwin-arm64 $(BIN_DIR)/darwin-x64 $(BIN_DIR)/linux-arm64 $(BIN_DIR)/linux-x64 $(BIN_DIR)/win32-arm64 $(BIN_DIR)/win32-x64
	rm -rf $(CACHE_DIR) dist out

## dev: watch webpack bundle for the extension client (for development)
dev:
	@echo "==> Watching extension webpack bundle (Ctrl-C to stop)..."
	npm run watch
