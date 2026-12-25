#!/usr/bin/env python3
"""Validate the runnable index before a Sweeparr image can be published/promoted."""

import argparse
import json
import sys


def verify(index, version):
    manifests = index.get("manifests", [])
    platforms = [
        (entry.get("platform", {}).get("os"), entry.get("platform", {}).get("architecture")) for entry in manifests
    ]
    if sorted(platforms) != [("linux", "amd64"), ("linux", "arm64")]:
        raise ValueError(f"expected only linux/amd64 and linux/arm64; found {platforms}")
    for entry in manifests:
        if entry.get("annotations", {}).get("vnd.docker.reference.type") == "attestation-manifest":
            raise ValueError("attestations must be stored as referrers, outside the runnable index")
    annotations = index.get("annotations", {})
    for key, value in {
        "title": "Sweeparr",
        "source": "https://github.com/fabsau/sweeparr",
        "url": "https://github.com/fabsau/sweeparr",
        "documentation": "https://github.com/fabsau/sweeparr#readme",
        "licenses": "MIT",
        "version": version,
    }.items():
        if annotations.get("org.opencontainers.image." + key) != value:
            raise ValueError(f"missing or incorrect image {key}")
    description = annotations.get("org.opencontainers.image.description", "")
    if not description.startswith("Sweeparr") or len(description) > 512:
        raise ValueError("a branded package description of at most 512 characters is required")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    try:
        verify(json.load(sys.stdin), args.version)
    except (ValueError, TypeError) as error:
        sys.exit(str(error))
    print("Verified two runnable Linux architectures, package branding and README linkage.")
