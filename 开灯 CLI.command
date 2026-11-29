#!/bin/zsh
set -euo pipefail
CLI_PROJECT_DIR="${0:A:h}"
CLI_BINARY="$CLI_PROJECT_DIR/bin/lightson"
if [[ -x "$CLI_PROJECT_DIR/lightson" ]]; then
    CLI_BINARY="$CLI_PROJECT_DIR/lightson"
fi
if [[ ! -x "$CLI_BINARY" ]]; then
    "$CLI_PROJECT_DIR/scripts/build-cli.sh"
fi
exec "$CLI_BINARY"
