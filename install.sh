#!/bin/sh
set -e

REPO="alysnnix/devproxy"
INSTALL_DIR="/usr/local/bin"

TAG=$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | grep '"tag_name"' | cut -d'"' -f4)

if [ -z "$TAG" ]; then
    echo "error: could not determine latest release" >&2
    exit 1
fi

echo "Installing devproxy ${TAG}..."

curl -fsSL "https://github.com/${REPO}/releases/download/${TAG}/devproxy" -o /tmp/devproxy
install -m 755 /tmp/devproxy "${INSTALL_DIR}/devproxy"
rm -f /tmp/devproxy

echo "devproxy ${TAG} installed to ${INSTALL_DIR}/devproxy"
