#!/usr/bin/env bash

set -euo pipefail

log() {
  echo "[INFO] $1"
}

err() {
  echo "[ERROR] $1" >&2
}
