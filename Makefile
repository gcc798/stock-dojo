GO ?= go
NPM ?= npm
PYTHON ?= .agents.work/tasks/model-eval/venv/bin/python
BUILD_DIR ?= .agents.work/build
BINARY := $(BUILD_DIR)/stock-dojo
GO_TAGS ?= sqlite_fts5

.PHONY: help deps frontend build run start test vet check check-backend index

help:
	@echo "make deps      安装锁定的前端依赖"
	@echo "make frontend  打包前端"
	@echo "make build     打包前端并构建后端"
	@echo "make run       构建并在前台启动网页服务"
	@echo "make check     打包前端、运行 Go 测试和静态检查"
	@echo "make check-backend  打包前端并运行全仓并发回归、静态检查和依赖解析"
	@echo "make index     用已配置的 Python 环境重建本地向量索引"

deps:
	$(NPM) --prefix web ci

frontend:
	$(NPM) --prefix web run build

build: frontend
	mkdir -p "$(BUILD_DIR)"
	$(GO) build -tags "$(GO_TAGS)" -o "$(BINARY)" .

run start: build
	"$(BINARY)"

test: frontend
	$(GO) test -tags "$(GO_TAGS)" ./...

vet: frontend
	$(GO) vet -tags "$(GO_TAGS)" ./...

check: test vet
	git diff --check

check-backend: frontend
	$(GO) test -race -count=1 -tags "$(GO_TAGS)" ./...
	$(GO) vet -tags "$(GO_TAGS)" ./...
	$(GO) list -tags "$(GO_TAGS)" ./... > /dev/null
	git diff --check

index:
	"$(PYTHON)" -B evaluation/semantic.py build
