"""Build and inspect local OCI images using synthetic project keys."""

import json
import os
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory
from uuid import uuid4


KEYS = {
    "BONNYREAD_TVDB_API_KEY": f"bonnyread-image-test-tvdb-{uuid4().hex}",
    "BONNYREAD_TMDB_API_KEY": f"bonnyread-image-test-tmdb-{uuid4().hex}",
}
KEY_BYTES = {value.encode() for value in KEYS.values()}
PROVENANCE_TYPES = {"https://slsa.dev/provenance/v0.2", "https://slsa.dev/provenance/v1"}
SECRET_OPTIONS = [
    "--secret", "id=tvdb_api_key,env=BONNYREAD_TVDB_API_KEY",
    "--secret", "id=tmdb_api_key,env=BONNYREAD_TMDB_API_KEY",
]
RELEASE_OPTIONS = [
    "--build-arg", "BONNYREAD_REQUIRE_PROJECT_KEYS=1",
    "--no-cache-filter", "binary",
]


def contains_key(data):
    return {key for key in KEY_BYTES if key in data}


def build(archive, options, env, missing=None):
    command = [
        "docker", "buildx", "build", "--platform", "linux/amd64",
        "--progress", "plain", "--sbom=true", "--provenance=mode=max",
        "--output", f"type=oci,compression=gzip,dest={archive}",
        *options, ".",
    ]
    result = subprocess.run(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if contains_key(result.stdout):
        raise AssertionError("A dummy key leaked into the build log")
    if missing and result.returncode and missing.encode() in result.stdout:
        return
    if result.returncode or missing:
        print(result.stdout.decode(errors="replace"), flush=True)
        raise AssertionError("Unexpected image build result")


def inspect(archive, expected_keys):
    with tarfile.open(archive) as oci:
        def blob(descriptor):
            algorithm, digest = descriptor["digest"].split(":")
            return oci.extractfile(f"blobs/{algorithm}/{digest}")

        def metadata(file):
            data = file.read()
            if contains_key(data):
                raise AssertionError("A dummy key leaked into OCI metadata or attestations")
            return json.loads(data)

        def manifests(index):
            for descriptor in index["manifests"]:
                manifest = metadata(blob(descriptor))
                if "manifests" in manifest:
                    yield from manifests(manifest)
                else:
                    yield manifest

        found_binary = False
        attestations = set()
        for manifest in manifests(metadata(oci.extractfile("index.json"))):
            config = metadata(blob(manifest["config"]))
            for layer in manifest["layers"]:
                if layer["mediaType"] == "application/vnd.in-toto+json":
                    attestations.add(metadata(blob(layer))["predicateType"])
                    continue
                if not config.get("history"):
                    raise AssertionError("Image config is missing its build history")
                with tarfile.open(fileobj=blob(layer), mode="r|*") as files:
                    for entry in files:
                        if not entry.isfile():
                            continue
                        keys = contains_key(files.extractfile(entry).read())
                        if entry.name.removeprefix("./") == "bonnyread":
                            if found_binary or keys != expected_keys:
                                raise AssertionError("Unexpected project keys in /bonnyread")
                            found_binary = True
                        elif keys:
                            raise AssertionError("A dummy key leaked into another image file")

        if not found_binary or "https://spdx.dev/Document" not in attestations or not attestations & PROVENANCE_TYPES:
            raise AssertionError("Expected a binary, an SBOM and max-mode provenance")


def main():
    clean_env = {name: value for name, value in os.environ.items() if name not in KEYS}
    with TemporaryDirectory() as temporary:
        archive = Path(temporary) / "image.tar"
        build(archive, RELEASE_OPTIONS + SECRET_OPTIONS, clean_env | KEYS)
        inspect(archive, KEY_BYTES)
        archive.unlink()
        print("Release image: both dummy keys in /bonnyread only, with clean history, attestations and build log", flush=True)

        build(archive, [], clean_env)
        inspect(archive, set())
        archive.unlink()
        print("Normal image: no dummy keys after building the release variant on the same builder", flush=True)

        build(
            archive, RELEASE_OPTIONS + SECRET_OPTIONS[:2],
            clean_env | {"BONNYREAD_TVDB_API_KEY": KEYS["BONNYREAD_TVDB_API_KEY"]},
            missing="BONNYREAD_TMDB_API_KEY is required for a release build",
        )
        print("Release image: missing key rejected", flush=True)


if __name__ == "__main__":
    main()
