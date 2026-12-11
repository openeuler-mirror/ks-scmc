#!/usr/bin/env bash

set -euo pipefail

log() {
  echo "[INFO] $1"
}

err() {
  echo "[ERROR] $1" >&2
}

KYINFO_FILE="/etc/.kyinfo"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

if [[ ! -f "$KYINFO_FILE" ]]; then
  err "Cannot Find $KYINFO_FILE."
  exit 1
fi

OS_NAME="$(
  awk '
    BEGIN { IGNORECASE=1 }
    /^[[:space:]]*name[[:space:]]*[:=]/ {
      line=$0
      sub(/^[[:space:]]*name[[:space:]]*[:=][[:space:]]*/, "", line)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
      gsub(/^"|"$/, "", line)
      print line
    }
  ' "$KYINFO_FILE" | tr -d "\r" | tail -n 1
)"
if [[ -z "$OS_NAME" ]]; then
  err "Cannot Parse Name From $KYINFO_FILE."
  err "Please Check File Content, Expected Formats Like 'name=xxx' Or 'name : xxx'."
  exit 1
fi

TARGET_DIR="$SCRIPT_DIR/$OS_NAME"
if [[ ! -d "$TARGET_DIR" ]]; then
  err "Cannot Find Dependency Directory: $TARGET_DIR."
  exit 1
fi

log "Detected System Name: $OS_NAME."
log "Entering Dependency Directory: $TARGET_DIR."
cd "$TARGET_DIR"

case "$OS_NAME" in
  KylinSec-Server-CYSR)
    log "Installing Python3 Pip RPM."
    rpm -Uvh --replacepkgs ./rpms/python3-pip-20.2.2-6.kb1.ky3_4.noarch.rpm

    log "Installing Offline Python Dependencies."
    /usr/bin/pip3 install --no-index --find-links=. ./*.whl ./*.tar.gz
    ;;

  KylinSec-Server-PG)
    log "Installing Specified Pip Wheel."
    python3 -m pip install pip-21.3.1-py3-none-any.whl

    log "Installing Python Dependencies With Trusted Hosts."
    python3 -m pip install * --trusted-host pypi.org --trusted-host files.pythonhosted.org
    ;;

  KylinSec-PG-NS)
    log "Installing RPM Dependencies."
    rpm -Uvh --replacepkgs ./ansible-python/*.rpm

    if [[ ! -d "./deps" ]]; then
      err "Cannot Find Nested Deps Directory: $TARGET_DIR/deps."
      exit 1
    fi

    log "Installing Offline Python Dependencies."
    cd ./deps
    python3 -m pip install --no-index --find-links=. *.whl *.tar.gz
    ;;

  *)
    err "Unsupported System Name: $OS_NAME."
    err "Supported Names: KylinSec-Server-CYSR, KylinSec-Server-PG, KylinSec-PG-NS."
    exit 1
    ;;
esac

log "Dependency Installation Completed."
log "Running Verification Commands."
python3 --version
python3 -m pip --version
ansible --version
