import argparse
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch


SCRIPTS = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("template_release", SCRIPTS / "template-release.py")
publisher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(publisher)

AWS = """import os
from pathlib import Path
import sys
from urllib.parse import urlsplit

args = sys.argv[1:]
root = Path(os.environ["FAKE_R2"])
if "put-object" in args or "head-object" in args:
    remote = root / args[args.index("--key") + 1]
    if "head-object" in args:
        print(remote.stat().st_size)
    else:
        assert args[args.index("--if-none-match") + 1] == "*"
        remote.parent.mkdir(parents=True, exist_ok=True)
        if remote.exists():
            sys.exit(1)
        remote.write_bytes(Path(args[args.index("--body") + 1]).read_bytes())
else:
    source = next(i for i, arg in enumerate(args) if arg.startswith("s3://"))
    remote = root / urlsplit(args[source]).path.lstrip("/")
    data = remote.read_bytes()
    if args[source + 1] == "-":
        sys.stdout.buffer.write(data)
        with (root / "reads").open("a") as log:
            log.write(remote.name + "\\n")
    else:
        Path(args[source + 1]).write_bytes(data)
"""


class TemplateReleaseTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.build = self.root / "build"
        self.build.mkdir()
        self.remote = self.root / "r2"
        self.remote.mkdir()
        self.guest = self.build / publisher.ROOTFS
        self.guest.write_bytes(b"guest")
        kernel = self.build / publisher.KERNEL
        kernel.write_bytes(b"kernel")
        manifest = {
            "configuration": {"guest_agent_network": True},
            "artifacts": [
                {"role": role, "size_bytes": path.stat().st_size, "sha256": publisher.sha256(path)}
                for path, role in ((kernel, "guest_kernel"), (self.guest, "ubuntu_guest_agent_ext4"))
            ],
        }
        (self.build / publisher.MANIFEST).write_text(json.dumps(manifest), encoding="utf-8")
        self.presets = self.root / "presets.json"
        self.presets.write_text(json.dumps([
            {"id": "base", "label": "Operator's image", "default_ttl_seconds": 120,
             "vcpu_count": 1, "memory_mib": 256, "max_vcpu_count": 2, "max_memory_mib": 512},
            {"id": "base-net", "label": "Network", "default_ttl_seconds": 120,
             "vcpu_count": 1, "memory_mib": 256, "max_vcpu_count": 2, "max_memory_mib": 512, "networking": True},
        ]), encoding="utf-8")
        aws = self.root / "aws"
        aws.write_text(f"#!{sys.executable}\n{AWS}", encoding="utf-8")
        aws.chmod(0o700)
        environment = patch.dict(os.environ, {
            "PATH": f"{self.root}:{os.environ['PATH']}", "FAKE_R2": str(self.remote),
            "R2_ACCOUNT": "a" * 32, "R2_TEMPLATES_BUCKET": "test-templates",
            "D1_ACCOUNT_ID": "b" * 32, "D1_DATABASE_ID": "a0000000-0000-0000-0000-000000000000", "D1_TOKEN": "mock",
        })
        environment.start()
        self.addCleanup(environment.stop)
        self.args = argparse.Namespace(directory=self.build, build_id="build-1", presets=self.presets, apply=True)

    def test_corrupt_build_stops_before_external_writes(self):
        self.guest.write_bytes(b"wrong")
        with patch.object(publisher, "update_catalog") as update:
            with self.assertRaisesRegex(ValueError, "SHA-256 does not match"):
                publisher.release(self.args)
            update.assert_not_called()
        self.assertEqual(list(self.remote.iterdir()), [])

    def test_preview_performs_no_external_writes(self):
        self.args.apply = False
        with patch.object(publisher, "update_catalog") as update:
            rows = publisher.release(self.args)
            update.assert_not_called()
        self.assertEqual(rows[0]["rootfs_sha256"], publisher.sha256(self.guest))
        self.assertEqual(list(self.remote.iterdir()), [])

    def test_remote_hash_conflict_blocks_catalog(self):
        prefix = self.remote / "templates/build-1"
        prefix.mkdir(parents=True)
        (prefix / publisher.ROOTFS).write_bytes(b"wrong")
        with patch.object(publisher, "update_catalog") as update:
            with self.assertRaisesRegex(ValueError, "different SHA-256"):
                publisher.release(self.args)
            update.assert_not_called()
        self.assertEqual((prefix / publisher.ROOTFS).read_bytes(), b"wrong")

    def test_verified_r2_rows_are_upserted_in_one_bound_query(self):
        database = sqlite3.connect(":memory:")
        self.addCleanup(database.close)
        database.row_factory = sqlite3.Row
        database.execute("""
            CREATE TABLE templates (
              id TEXT PRIMARY KEY, label TEXT, description TEXT, enabled INTEGER,
              default_ttl_seconds INTEGER, vcpu_count INTEGER, memory_mib INTEGER,
              max_vcpu_count INTEGER, max_memory_mib INTEGER, networking INTEGER,
              build_id TEXT, r2_prefix TEXT, kernel_sha256 TEXT, rootfs_sha256 TEXT,
              manifest_sha256 TEXT, updated_at TEXT DEFAULT CURRENT_TIMESTAMP
            ) STRICT
        """)

        def query(request, timeout):
            reads = (self.remote / "reads").read_text(encoding="utf-8").splitlines()
            self.assertEqual(reads[-3:], list(publisher.ARTIFACTS))
            body = json.loads(request.data)
            self.assertEqual(len(body["params"]), 1)
            result = database.execute(body["sql"], body["params"])
            return io.BytesIO(json.dumps({"success": True, "result": [{
                "success": True, "results": [dict(row) for row in result],
            }]}).encode())

        with patch.object(publisher, "urlopen", side_effect=query) as api:
            expected = publisher.release(self.args)
            self.assertEqual(publisher.release(self.args), expected)
            self.assertEqual(api.call_count, 2)
        rows = database.execute("SELECT * FROM templates ORDER BY id").fetchall()
        self.assertEqual([row["label"] for row in rows], ["Operator's image", "Network"])
        self.assertEqual([row["networking"] for row in rows], [0, 1])
        self.assertEqual([row["rootfs_sha256"] for row in rows], [hashlib.sha256(b"guest").hexdigest()] * 2)

    def test_sync_rejects_wrong_manifest_pin_and_changed_rootfs(self):
        prefix = self.remote / "templates/build-1"
        prefix.mkdir(parents=True)
        for name in publisher.ARTIFACTS:
            (prefix / name).write_bytes((self.build / name).read_bytes())
        dest = self.root / "installed"
        dest.mkdir()
        installed = dest / publisher.ROOTFS
        installed.write_bytes(b"existing")

        def sync(manifest_sha):
            return subprocess.run(
                ["bash", str(SCRIPTS / "sync-template-from-r2.sh")], capture_output=True, text=True,
                env={**os.environ, "BUILD_ID": "build-1", "DEST": str(dest),
                     "MIN_FREE_DISK_MIB": "1", "EXPECTED_MANIFEST_SHA256": manifest_sha},
            )

        failed = sync("0" * 64)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn("expected catalog digest", failed.stderr)
        manifest_sha = publisher.sha256(self.build / publisher.MANIFEST)
        (prefix / publisher.ROOTFS).write_bytes(b"wrong")
        failed = sync(manifest_sha)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn("SHA-256 does not match the manifest", failed.stderr)
        self.assertEqual(installed.read_bytes(), b"existing")
        (prefix / publisher.ROOTFS).write_bytes(b"guest")
        verified = sync(manifest_sha)
        self.assertEqual(verified.returncode, 0, verified.stderr)
        self.assertEqual(installed.read_bytes(), b"guest")
