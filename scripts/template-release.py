#!/usr/bin/env python3
"""Verify template artifacts and publish an immutable R2 build before updating D1."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.request import Request, urlopen


KERNEL = "vmlinux"
ROOTFS = "guest-rootfs.ext4"
MANIFEST = "guest-boot-artifacts.json"
ARTIFACTS = (KERNEL, ROOTFS, MANIFEST)
MAX_MANIFEST_BYTES = 128 * 1024  # Same operator-file limit as the supervisor.
VARIANT_FIELDS = {
    "id", "label", "description", "enabled", "default_ttl_seconds", "vcpu_count",
    "memory_mib", "max_vcpu_count", "max_memory_mib", "networking",
}
CATALOG_FIELDS = ("id", "build_id", "kernel_sha256", "rootfs_sha256", "manifest_sha256")

# The WHERE disambiguates UPSERT from a join's ON clause in SQLite.
UPSERT = """
INSERT INTO templates (
  id, label, description, enabled, default_ttl_seconds, vcpu_count, memory_mib,
  max_vcpu_count, max_memory_mib, networking, build_id, r2_prefix,
  kernel_sha256, rootfs_sha256, manifest_sha256
)
SELECT value->>'$.id', value->>'$.label', value->>'$.description',
  value->>'$.enabled', value->>'$.default_ttl_seconds', value->>'$.vcpu_count',
  value->>'$.memory_mib', value->>'$.max_vcpu_count', value->>'$.max_memory_mib',
  value->>'$.networking', value->>'$.build_id', value->>'$.r2_prefix',
  value->>'$.kernel_sha256', value->>'$.rootfs_sha256', value->>'$.manifest_sha256'
FROM json_each(?1) WHERE true
ON CONFLICT(id) DO UPDATE SET
  label=excluded.label, description=excluded.description, enabled=excluded.enabled,
  default_ttl_seconds=excluded.default_ttl_seconds, vcpu_count=excluded.vcpu_count,
  memory_mib=excluded.memory_mib, max_vcpu_count=excluded.max_vcpu_count,
  max_memory_mib=excluded.max_memory_mib, networking=excluded.networking,
  build_id=excluded.build_id, r2_prefix=excluded.r2_prefix,
  kernel_sha256=excluded.kernel_sha256, rootfs_sha256=excluded.rootfs_sha256,
  manifest_sha256=excluded.manifest_sha256, updated_at=CURRENT_TIMESTAMP
RETURNING id, build_id, kernel_sha256, rootfs_sha256, manifest_sha256
"""


def regular_file(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"expected a regular artifact file: {path}")
    return path


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def reject_duplicate_keys(pairs):
    value = {}
    for key, item in pairs:
        if key in value:
            raise ValueError(f"duplicate JSON key: {key}")
        value[key] = item
    return value


def verify_artifacts(directory, expected_manifest=None):
    manifest_path = regular_file(directory / MANIFEST)
    with manifest_path.open("rb") as stream:
        manifest_bytes = stream.read(MAX_MANIFEST_BYTES + 1)
    if len(manifest_bytes) > MAX_MANIFEST_BYTES:
        raise ValueError(f"{MANIFEST}: exceeds 128 KiB")
    manifest_sha = hashlib.sha256(manifest_bytes).hexdigest()
    if expected_manifest is not None and manifest_sha != expected_manifest:
        raise ValueError(f"{MANIFEST}: SHA-256 does not match the expected catalog digest")
    manifest = json.loads(manifest_bytes.decode("utf-8"), object_pairs_hook=reject_duplicate_keys)
    if not isinstance(manifest, dict) or not isinstance(manifest.get("artifacts"), list):
        raise ValueError(f"{MANIFEST}: missing artifacts")
    digests = {MANIFEST: manifest_sha}
    for name, role in ((KERNEL, "guest_kernel"), (ROOTFS, "ubuntu_guest_agent_ext4")):
        matches = [item for item in manifest["artifacts"] if isinstance(item, dict) and item.get("role") == role]
        if len(matches) != 1:
            raise ValueError(f"{MANIFEST}: expected one {role} artifact")
        artifact = matches[0]
        digest, size = artifact.get("sha256"), artifact.get("size_bytes")
        if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
            raise ValueError(f"{MANIFEST}: invalid {role} SHA-256")
        path = regular_file(directory / name)
        if type(size) is not int or size <= 0 or path.stat().st_size != size:
            raise ValueError(f"{name}: size does not match the manifest")
        if sha256(path) != digest:
            raise ValueError(f"{name}: SHA-256 does not match the manifest")
        digests[name] = digest
    return manifest, digests


def bounded_integer(variant, key, minimum, maximum, step=1):
    value = variant.get(key)
    if type(value) is not int or not minimum <= value <= maximum or value % step != 0:
        raise ValueError(f"{variant['id']}: invalid {key}")
    return value


def catalog_rows(path, build_id, manifest, digests):
    variants = json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=reject_duplicate_keys)
    if not isinstance(variants, list) or not variants:
        raise ValueError("presets must be a nonempty JSON array")
    rows, ids = [], set()
    configuration = manifest.get("configuration")
    supports_network = isinstance(configuration, dict) and configuration.get("guest_agent_network") is True
    for variant in variants:
        if not isinstance(variant, dict) or variant.keys() - VARIANT_FIELDS:
            raise ValueError("preset contains unknown fields")
        identifier = variant.get("id")
        if not isinstance(identifier, str) or not re.fullmatch(r"[a-z][a-z0-9_-]{0,63}", identifier) or identifier in ids:
            raise ValueError("preset IDs must be valid and unique")
        ids.add(identifier)
        label, description = variant.get("label"), variant.get("description", "")
        if not isinstance(label, str) or not label.strip() or not isinstance(description, str):
            raise ValueError(f"{identifier}: invalid label or description")
        enabled, networking = variant.get("enabled", True), variant.get("networking", False)
        if type(enabled) is not bool or type(networking) is not bool or (networking and not supports_network):
            raise ValueError(f"{identifier}: invalid enabled flag or unsupported networking")
        cpus = bounded_integer(variant, "vcpu_count", 1, 32)
        memory = bounded_integer(variant, "memory_mib", 128, 32768, 128)
        rows.append({
            "id": identifier, "label": label, "description": description, "enabled": enabled,
            "default_ttl_seconds": bounded_integer(variant, "default_ttl_seconds", 30, 86400),
            "vcpu_count": cpus, "memory_mib": memory, "networking": networking,
            "max_vcpu_count": bounded_integer(variant, "max_vcpu_count", cpus, 32),
            "max_memory_mib": bounded_integer(variant, "max_memory_mib", memory, 32768, 128),
            "build_id": build_id, "r2_prefix": f"templates/{build_id}",
            "kernel_sha256": digests[KERNEL], "rootfs_sha256": digests[ROOTFS],
            "manifest_sha256": digests[MANIFEST],
        })
    return rows


def required_env(name, pattern=None):
    value = os.environ.get(name, "")
    if not value or (pattern and not re.fullmatch(pattern, value)):
        raise ValueError(f"configure {name}")
    return value


def publish_r2(directory, prefix, endpoint, bucket, digests):
    aws = ["aws", "--no-cli-pager", "--region", "auto", "--endpoint-url", endpoint]
    for name in ARTIFACTS:
        key = f"{prefix}/{name}"
        result = subprocess.run(
            [*aws, "s3api", "put-object", "--bucket", bucket, "--key", key,
             "--if-none-match", "*", "--body", str(directory / name)],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=False,
        )
        # The PUT may have succeeded with a lost response or another run may
        # have already created this key. Only the actual bytes settle either case.
        with subprocess.Popen(
            [*aws, "s3", "cp", f"s3://{bucket}/{key}", "-", "--no-progress"],
            stdout=subprocess.PIPE,
        ) as download:
            with download.stdout as stream:
                remote = hashlib.file_digest(stream, "sha256").hexdigest()
            if download.wait() != 0:
                reason = result.stderr.decode(errors="replace").strip().splitlines()
                detail = f" ({reason[0]})" if reason else ""
                raise ValueError(f"cannot verify R2 object {key}{detail}")
        if remote != digests[name]:
            raise ValueError(f"R2 object {key} has a different SHA-256. Use a new build ID.")


def update_catalog(rows, account, database, token):
    url = f"https://api.cloudflare.com/client/v4/accounts/{account}/d1/database/{database}/query"
    request = Request(
        url, data=json.dumps({"sql": UPSERT, "params": [json.dumps(rows)]}).encode(),
        headers={"Content-Type": "application/json"},
    )
    request.add_unredirected_header("Authorization", f"Bearer {token}")
    with urlopen(request, timeout=30) as response:
        payload = json.load(response)
    results = payload.get("result") if isinstance(payload, dict) and payload.get("success") is True else None
    if not isinstance(results, list) or len(results) != 1 or not isinstance(results[0], dict) or results[0].get("success") is not True:
        raise ValueError("D1 did not confirm the catalog update")
    expected = [{field: row[field] for field in CATALOG_FIELDS} for row in rows]
    actual = results[0].get("results")
    if not isinstance(actual, list) or any(not isinstance(row, dict) or not isinstance(row.get("id"), str) for row in actual):
        raise ValueError("D1 returned invalid catalog rows")
    if sorted(actual, key=lambda row: row["id"]) != sorted(expected, key=lambda row: row["id"]):
        raise ValueError("D1 returned catalog digests different from the verified release")


def release(args):
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}", args.build_id):
        raise ValueError("invalid build ID")
    if not args.apply:
        manifest, digests = verify_artifacts(args.directory)
        return catalog_rows(args.presets, args.build_id, manifest, digests)
    r2_account = required_env("R2_ACCOUNT", r"[0-9a-f]{32}")
    bucket = required_env("R2_TEMPLATES_BUCKET", r"[a-z0-9][a-z0-9-]{1,61}[a-z0-9]")
    d1_account = required_env("D1_ACCOUNT_ID", r"[0-9a-f]{32}")
    database = required_env("D1_DATABASE_ID", r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")
    token = required_env("D1_TOKEN", r"[A-Za-z0-9_-]+")
    # Stage private copies on the build filesystem. A mounted source may still
    # change, but the bytes verified here are the only bytes sent to R2.
    with tempfile.TemporaryDirectory(prefix=".template-release-", dir=args.directory.parent) as tmp:
        directory = Path(tmp)
        sources = [str(regular_file(args.directory / name)) for name in ARTIFACTS]
        subprocess.run(["cp", "--reflink=auto", "--sparse=always", "--", *sources, str(directory)], check=True)
        manifest, digests = verify_artifacts(directory)
        rows = catalog_rows(args.presets, args.build_id, manifest, digests)
        publish_r2(directory, rows[0]["r2_prefix"], f"https://{r2_account}.r2.cloudflarestorage.com", bucket, digests)
        update_catalog(rows, d1_account, database, token)
    return rows


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    verify = commands.add_parser("verify", help="validate local artifacts and print their SHA-256 digests")
    verify.add_argument("directory", type=Path)
    verify.add_argument("--manifest-sha256", help="pin the manifest to its digest from the D1 catalog")
    publish = commands.add_parser("publish", help="verify a build and preview its catalog rows")
    publish.add_argument("directory", type=Path)
    publish.add_argument("build_id")
    publish.add_argument("presets", type=Path)
    publish.add_argument("--apply", action="store_true", help="upload verified artifacts and update D1")
    args = parser.parse_args()
    try:
        result = verify_artifacts(args.directory, args.manifest_sha256)[1] if args.command == "verify" else release(args)
    except (OSError, ValueError, subprocess.CalledProcessError) as err:
        print(f"template release: {err}", file=sys.stderr)
        return 1
    print(json.dumps(result, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
