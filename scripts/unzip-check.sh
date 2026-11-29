#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

cargo test --manifest-path services/unzip/Cargo.toml -- --test-threads=8

if [[ "${UNZIP_RUN_SIZE:-}" == "1" ]]; then
	cargo test --manifest-path services/unzip/Cargo.toml --test size_boundary -- --ignored --test-threads=1 --nocapture
fi
