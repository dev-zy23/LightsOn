#!/bin/zsh
set -euo pipefail

CLI_PROJECT_DIR="${0:A:h:h}"
cd "$CLI_PROJECT_DIR"
CLI_GO_VERSION="$(awk '$1 == "go" { print $2; exit }' go.mod)"
if command -v go >/dev/null; then
    CLI_GO="$(command -v go)"
else
    CLI_GO="$HOME/.local/share/go/$CLI_GO_VERSION/bin/go"
fi
if [[ ! -x "$CLI_GO" ]]; then
    print -u2 "请安装 Go $CLI_GO_VERSION 或更新版本，然后重新运行。"
    exit 1
fi
CLI_MIN_MACOS="$(awk -F= '$1 ~ /MACOSX_DEPLOYMENT_TARGET/ { gsub(/[[:space:]]/, "", $2); print $2; exit }' config/build.env)"
if [[ -z "$CLI_MIN_MACOS" ]]; then
    print -u2 "config/build.env 缺少 MACOSX_DEPLOYMENT_TARGET。"
    exit 1
fi
mkdir -p bin
CLI_CC="$(xcrun --find clang)"
CLI_SDK="$(xcrun --sdk macosx --show-sdk-path)"
CLI_BUILD_DIR="$(mktemp -d "$CLI_PROJECT_DIR/bin/.build.XXXXXX")"
trap 'rm -rf "$CLI_BUILD_DIR"' EXIT
if [[ "${1:-}" == "--universal" ]]; then
    for CLI_GO_ARCH in arm64 amd64; do
        CLI_CLANG_ARCH="$CLI_GO_ARCH"
        [[ "$CLI_GO_ARCH" == amd64 ]] && CLI_CLANG_ARCH=x86_64
        env CGO_ENABLED=1 GOOS=darwin GOARCH="$CLI_GO_ARCH" CC="$CLI_CC" SDKROOT="$CLI_SDK" \
            CGO_CFLAGS="-O2 -isysroot \"$CLI_SDK\" -mmacosx-version-min=$CLI_MIN_MACOS -arch $CLI_CLANG_ARCH" \
            CGO_LDFLAGS="-isysroot \"$CLI_SDK\" -mmacosx-version-min=$CLI_MIN_MACOS -arch $CLI_CLANG_ARCH" \
            "$CLI_GO" build -trimpath -buildvcs=false -ldflags='-s -w' \
                -o "$CLI_BUILD_DIR/lightson-$CLI_GO_ARCH" ./cmd/lightson
    done
    lipo -create "$CLI_BUILD_DIR/lightson-arm64" "$CLI_BUILD_DIR/lightson-amd64" -output "$CLI_BUILD_DIR/lightson"
else
    env CGO_ENABLED=1 CC="$CLI_CC" SDKROOT="$CLI_SDK" \
        CGO_CFLAGS="-O2 -isysroot \"$CLI_SDK\" -mmacosx-version-min=$CLI_MIN_MACOS" \
        CGO_LDFLAGS="-isysroot \"$CLI_SDK\" -mmacosx-version-min=$CLI_MIN_MACOS" \
        "$CLI_GO" build -trimpath -buildvcs=false -ldflags='-s -w' -o "$CLI_BUILD_DIR/lightson" ./cmd/lightson
fi
codesign --force --sign - "$CLI_BUILD_DIR/lightson"
codesign --verify --strict "$CLI_BUILD_DIR/lightson"
mv -f "$CLI_BUILD_DIR/lightson" bin/lightson
"$CLI_PROJECT_DIR/bin/lightson" --version
