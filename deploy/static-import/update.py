"""Update the bridge, retaining one local release for rollback."""

from __future__ import annotations

import json
import subprocess
from pathlib import Path

REPOSITORY = "ghcr.io/life-ustc/static-import-bridge"
SOURCE = "https://github.com/Life-USTC/static-import-bridge"
COMPOSE = ["compose", "-f", "compose.yml"]


def docker(*args: str) -> str:
    return subprocess.check_output(["docker", *args], text=True).strip()


def inspect_images(ids: list[str]) -> list[dict]:
    return json.loads(docker("image", "inspect", *ids)) if ids else []


def container_images(*filters: str) -> set[str]:
    ids = docker("ps", "-aq", *filters).split()
    if not ids:
        return set()
    return {item["Image"] for item in json.loads(docker("inspect", *ids))}


def prune_images(keep: set[str]) -> None:
    # Include stopped containers: their images may still be needed for recovery.
    keep |= container_images()
    ids = sorted(set(docker(
        "image", "ls", "-q", "--no-trunc", "--filter",
        f"label=org.opencontainers.image.source={SOURCE}",
    ).split()))
    for item in inspect_images(ids):
        if item["Id"] in keep:
            continue
        tags = item.get("RepoTags") or []
        if any(not tag.startswith(REPOSITORY + ":") for tag in tags):
            continue
        # Never force removal. Docker also protects containers created since
        # the inspection above; failures leave the image for the next update.
        try:
            docker("image", "rm", *(tags or [item["Id"]]))
            print(f"Removed old bridge image {item['Id']}", flush=True)
        except subprocess.CalledProcessError:
            print(f"Retained busy bridge image {item['Id']}", flush=True)


def update(state: Path = Path("previous-images.json")) -> None:
    before = container_images("--filter", "label=com.docker.compose.project=static-import")
    previous = set(json.loads(state.read_text())) if state.exists() else set()
    docker(*COMPOSE, "up", "--detach", "--pull", "always", "--quiet-pull",
           "--wait", "--wait-timeout", "120")
    after = container_images("--filter", "label=com.docker.compose.project=static-import")
    if not after:
        raise RuntimeError("No bridge containers found after update")
    if before - after:
        previous = before - after
        temporary = state.with_suffix(".tmp")
        temporary.write_text(json.dumps(sorted(previous)) + "\n")
        temporary.replace(state)
    prune_images(after | previous)


if __name__ == "__main__":
    update()
