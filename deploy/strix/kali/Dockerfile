# Strix Kali sandbox + AD/internal tooling.
# Build on the SERVER only (no tools installed on the Mac):
#   docker build --network=host \
#     --build-arg BASE=ghcr.io/usestrix/strix-sandbox@sha256:3f1bf575830745935d8102aadcf70de66e4c3df174ecc375c715c51bf81ca719 \
#     -t cairn/strix-kali:2026-12-13 docker/strix-kali
ARG BASE
FROM ${BASE}
USER root
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get \
      -o Acquire::http::Proxy=false \
      -o Acquire::https::Proxy=false \
      update \
 && apt-get \
      -o Acquire::http::Proxy=false \
      -o Acquire::https::Proxy=false \
      install -y --no-install-recommends \
      netexec impacket-scripts enum4linux-ng bloodhound.py \
      ldap-utils smbclient smbmap \
      nikto whatweb gobuster feroxbuster \
 && rm -rf /var/lib/apt/lists/*
# 保持原镜像的非 root 用户，Strix entrypoint 会自行处理代理/CA。
USER pentester
