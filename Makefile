GOLANG_VERSION := 1.26.10

APP_NAME := tf-runner
APP_VERSION := $(shell awk -F'"' '/^var Version = / {print $$2}' vars.go)

.DEFAULT_GOAL := help
.PHONY: build build-mac build-linux

help:
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z_-]+:.*?##/ \
	{ printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build for current platform
	CGO_ENABLED=0 go build -a \
	-ldflags "-s -w -X 'main.Version=$(APP_VERSION)'" \
	-o $(APP_NAME)

build-mac: ## Build for macOS
	CGO_ENABLED=0 go build -a \
	-ldflags "-s -w -X 'main.Version=$(APP_VERSION)'" \
	-o build/$(APP_NAME)_macos_arm64
	sha256sum build/$(APP_NAME)_macos_arm64 > build/$(APP_NAME)_macos_arm64.sha256

build-linux: ## Build for Linux
	GOOS=linux GOARCH=amd64 go build -a \
	-ldflags "-s -w -X 'main.Version=$(APP_VERSION)'" \
	-o build/$(APP_NAME)_linux_amd64
	sha256sum build/$(APP_NAME)_linux_amd64 > build/$(APP_NAME)_linux_amd64.sha256
