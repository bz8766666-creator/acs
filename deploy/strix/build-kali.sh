#!/usr/bin/env bash
# Reproduce the pinned Strix Kali sandbox image. Run on the server.
# The base digest and expected derived digest are fixed in versions.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
BASE="${STRIX_BASE_IMAGE:-ghcr.io/usestrix/strix-sandbox@sha256:3f1bf575830745935d8102aadcf70de66e4c3df174ecc375c715c51bf81ca719}"
TAG="${STRIX_KALI_TAG:-cairn/strix-kali:2026-12-13}"
docker build --network=host --build-arg "BASE=$BASE" -t "$TAG" deploy/strix/kali
docker image inspect "$TAG" --format '{{.Id}} {{json .RepoDigests}}'
