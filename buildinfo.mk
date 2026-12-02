# バイナリに埋め込むビルド情報 (pkg/buildinfo)。cmd/*/Makefile から include する。
#   BUILD_NUMBER: 環境変数で指定可 (CI の run_number など)。未指定なら git のコミット数。
BUILD_PKG := github.com/takara9/marmot/pkg/buildinfo
BUILD_NUMBER ?= $(shell git rev-list --count HEAD 2>/dev/null || echo unknown)
# 未コミットの変更がある場合は -dirty を付ける
BUILD_COMMIT := $(shell c=$$(git rev-parse --short HEAD 2>/dev/null) && { git diff --quiet HEAD -- 2>/dev/null || c=$$c-dirty; echo $$c; } || echo unknown)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILD_LDFLAGS := -X $(BUILD_PKG).Number=$(BUILD_NUMBER) -X $(BUILD_PKG).Commit=$(BUILD_COMMIT) -X $(BUILD_PKG).Date=$(BUILD_DATE)
