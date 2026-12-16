#!/usr/bin/env python3
"""Verify workflow actions and Docker build bases are pinned.

CI and release builds execute third-party GitHub Actions and pull Docker base
images. A floating `@vN` action tag or a tag-only `FROM` can silently change
the code that runs in a privileged release job. This check keeps those
references pinned while Dependabot updates them explicitly.

Usage: python3 scripts/verify_supply_chain.py [repo-root]
"""

from __future__ import annotations

import json
import os
import re
import sys
from pathlib import Path

ACTION_USES = re.compile(r"^\s*(?:-\s*)?uses:\s*(\S+)")
PINNED_ACTION = re.compile(r"@[0-9a-f]{40}$")
PINNED_DOCKER = re.compile(r"@sha256:[0-9a-f]{64}$")
VERSION_COMMENT = re.compile(r"#\s*v\d+(?:\.\d+){0,2}\b")
FROM_LINE = re.compile(r"^\s*FROM\s+(.+)$", re.IGNORECASE)


def check_workflows(root: Path) -> tuple[int, list[str]]:
    errors: list[str] = []
    refs = 0
    workflows = sorted(list((root / ".github" / "workflows").glob("*.yml")) +
                       list((root / ".github" / "workflows").glob("*.yaml")))
    for path in workflows:
        for lineno, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
            stripped = raw.strip()
            if not stripped or stripped.startswith("#"):
                continue
            match = ACTION_USES.match(raw)
            if not match:
                continue
            ref = match.group(1).split("#", 1)[0].strip()
            if ref.startswith("./"):
                continue
            refs += 1
            where = f"{path.relative_to(root)}:{lineno}"
            if ref.startswith("docker://"):
                if not PINNED_DOCKER.search(ref):
                    errors.append(f"{where}: docker:// reference is not digest-pinned: {ref}")
                continue
            if not PINNED_ACTION.search(ref):
                errors.append(f"{where}: action is not pinned to a 40-char commit SHA: {ref}")
                continue
            if not VERSION_COMMENT.search(raw):
                errors.append(f"{where}: pinned action is missing a '# vX.Y.Z' version comment: {ref}")
    return refs, errors


def check_dockerfiles(root: Path) -> tuple[int, list[str]]:
    errors: list[str] = []
    count = 0
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d not in {".git", "node_modules", ".next", "out", "dist"}]
        for name in sorted(filenames):
            if not name.startswith("Dockerfile"):
                continue
            path = Path(dirpath) / name
            count += 1
            for lineno, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
                match = FROM_LINE.match(raw)
                if not match:
                    continue
                tokens = match.group(1).split()
                image = next((t for t in tokens if not t.startswith("--")), "")
                if image == "scratch":
                    continue
                rel = path.relative_to(root).as_posix()
                if image == "${BASE}":
                    if rel == "deploy/strix/kali/Dockerfile":
                        continue
                    errors.append(f"{rel}:{lineno}: variable base image is only allowed in the Strix Kali Dockerfile")
                    continue
                if not PINNED_DOCKER.search(image):
                    errors.append(f"{rel}:{lineno}: base image is not pinned to an OCI digest: {image}")
    return count, errors


def check_strix_versions(root: Path) -> list[str]:
    errors: list[str] = []
    path = root / "deploy" / "strix" / "versions.json"
    if not path.exists():
        return errors
    data = json.loads(path.read_text(encoding="utf-8"))
    for key in ("base_image", "kali_image"):
        value = str(data.get(key, ""))
        if not PINNED_DOCKER.search(value):
            errors.append(f"{path.relative_to(root)}: {key} is not digest-pinned: {value}")
    return errors


def main() -> int:
    root = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parents[1]
    refs, action_errors = check_workflows(root)
    dockerfiles, docker_errors = check_dockerfiles(root)
    version_errors = check_strix_versions(root)
    errors = action_errors + docker_errors + version_errors
    if errors:
        print("Supply-chain pin check failed:", file=sys.stderr)
        for err in errors:
            print(f"  - {err}", file=sys.stderr)
        return 1
    print(f"supply-chain pins ok: {refs} external action uses across {len(list((root / '.github' / 'workflows').glob('*.y*ml')))} workflows; {dockerfiles} Dockerfiles")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
