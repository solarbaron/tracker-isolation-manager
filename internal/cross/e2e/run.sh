#!/bin/sh
# Real cross-seed, real qBittorrent, pretend Prowlarr. CS_DIR must be
# on a file system with reflinks (btrfs, xfs, zfs) and is emptied.
set -eu
cd "$(dirname "$0")"
: "${CS_DIR:?a folder for the test}"
mkdir -p "$CS_DIR"
export CGO_ENABLED=0 CS_E2E=1 CS_DIR CS_FAKE="$CS_DIR/fakebin" TIM_CROSS_PREFIX=cs-
go build -o "$CS_FAKE" ./fake
go test ${CS_OVERLAY:+-overlay="$CS_OVERLAY"} -count=1 -v -timeout 20m "$@" .
