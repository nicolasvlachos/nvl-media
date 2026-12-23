"""Run opt-in integrations with short-lived Docker fixtures bound only to loopback."""

import argparse
import csv
import http.client
import json
import os
import secrets
import signal
import socket
import subprocess
import sys
import time
from collections import Counter
from contextlib import contextmanager, ExitStack
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
RUSTFS = "rustfs/rustfs@sha256:2b7ab5b97481d4670de29826b09999ec809ad94e1825cec39642023477742620"
CLAMAV = "clamav/clamav@sha256:ee425afd8686954aa1cb6588d92d38ede7b26323e8a1c16b4a9fa1d05032463a"
# The disposable database has one harmless test signature. No network updates.
CLAMD = """
mkdir /tmp/sigs
echo 'NVL.Synthetic.Fixture:0:*:4e564c5f5343414e5f544553545f4d41524b4552' >/tmp/sigs/fixture.ndb
printf '%s\\n' 'Foreground yes' 'TCPSocket 3310' 'DatabaseDirectory /tmp/sigs' 'StreamMaxLength 16M' 'MaxThreads 6' >/tmp/fixture.conf
exec clamd --config-file=/tmp/fixture.conf
"""


def ready(service, port):
    if service == "clamd":
        with socket.create_connection(("127.0.0.1", port), timeout=1) as conn:
            conn.sendall(b"zPING\0")
            return conn.makefile("rb").read(5) == b"PONG\0"
    client = http.client.HTTPConnection("127.0.0.1", port, timeout=1)
    try:
        client.request("GET", "/health")
        response = client.getresponse()
        return response.status < 500
    finally:
        client.close()


@contextmanager
def container(service, internal, args, env):
    cid = subprocess.check_output(
        ["docker", "run", "--rm", "-d", "-p", f"127.0.0.1::{internal}", *args],
        env=env,
        text=True,
    ).strip()
    try:
        binding = subprocess.check_output(
            ["docker", "port", cid, str(internal)], text=True
        ).strip()
        address, number = binding.rsplit(":", 1)
        if address != "127.0.0.1":
            raise RuntimeError(f"Unexpected {service} binding")
        port = int(number)
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            try:
                if ready(service, port):
                    break
            except (OSError, http.client.HTTPException):
                pass
            time.sleep(0.25)
        else:
            raise RuntimeError(f"{service} did not become ready")
        print(f"{service} ready on loopback", flush=True)
        yield port
    finally:
        subprocess.run(
            ["docker", "stop", "-t", "5", cid], check=True, stdout=subprocess.DEVNULL
        )


def go_cases(directory, env, pattern=None):
    cmd = ["go", "test", "-json", "-count=1", "-race", "-shuffle=70561"]
    if pattern:
        cmd += ["-run", pattern, "."]
    else:
        cmd += ["./..."]
    # A parent test with multiple subtests is not a separate case.
    result = subprocess.run(
        cmd, cwd=ROOT / directory, env=env, text=True, stdout=subprocess.PIPE
    )
    cases = {}
    parents = set()
    for line in result.stdout.splitlines():
        event = json.loads(line)
        if result.returncode and event.get("Output"):
            print(event["Output"], end="", file=sys.stderr)
        if event["Action"] not in {"pass", "fail", "skip"} or not event.get("Test"):
            continue
        pkg, name = event["Package"], event["Test"]
        if (pkg, name) in cases:
            raise RuntimeError(f"Duplicate test result in {directory}: {name}")
        cases[(pkg, name)] = event["Action"]
        while "/" in name:
            name = name.rsplit("/", 1)[0]
            parents.add((pkg, name))
    result.check_returncode()
    skipped = [name for (_, name), outcome in cases.items() if outcome == "skip"]
    if skipped:
        raise RuntimeError(f"Skipped tests in {directory}: {skipped}")
    return [
        (pkg, name, status)
        for (pkg, name), status in sorted(cases.items())
        if (pkg, name) not in parents
    ]


def native_cases(env):
    directory = "test/integration/postgres/testdata/native"
    expected = (ROOT / directory / "cases.txt").read_text().splitlines()
    rows = go_cases(directory, env)
    actual = [name for _, name, outcome in rows if outcome == "pass"]
    if len(set(expected)) != 256 or len(rows) != 256 or sorted(actual) != expected:
        raise RuntimeError("Missing, repeated or unexpected native media cases")
    print("256 native worker and lifecycle cases passed", flush=True)
    return rows


def run(mode, env):
    if mode == "herd":
        subprocess.run(
            ["bash", "internal/scripts/laravel-host.sh", "--herd"], cwd=ROOT, env=env, check=True
        )
        return
    results = []
    # These use the same PostgreSQL advisory lock. Never overlap modules.
    modules = {
        ".": 3212,
        "adapters/s3": 117,
        "adapters/laravel": 111,
        "test/integration/postgres": 1602,
    }
    if mode == "live":
        modules = {"adapters/s3": 44, "media/scanner": 24}
    for directory, minimum in modules.items():
        rows = go_cases(directory, env, "^TestLive" if mode == "live" else None)
        print(f"{directory} passed {len(rows)} cases", flush=True)
        if len(rows) < minimum:
            raise RuntimeError(f"Expected at least {minimum} cases in {directory}")
        results.extend(rows)
    if mode == "release":
        results.extend(native_cases(env))
        # A growing unrelated suite must not mask a lost regression matrix.
        expected = {
            "TestJournalClock": 420,
            "TestGrantClock": 200,
            "TestRanges": 196,
            "TestReaderPosition": 144,
            "TestUpgradeConnectionSettings": 32,
            "TestUpgradeIndexMetadata": 8,
            "TestUpgradeExistingColumn": 6,
            "TestUpgradeLedgerRollback": 6,
            "TestJournalConstraints": 8,
            "TestMixedLeases": 40,
            "TestZeroSuffixRange": 8,
            "TestDeadlinePaths": 48,
            "TestConcurrentWriters": 3,
            "TestObservation": 3,
            "TestConcurrentConversions": 2,
            "TestInitializationRecovery": 4,
            "TestBucketReadiness": 5,
            "TestUTCProjections": 4,
            "TestUTCPostgres": 1,
            "TestVariationDimensions": 14,
            "TestProcessorCancellation": 8,
            "TestMissingWorkerPolicy": 4,
            "TestWorkerPolicyRecovery": 1,
            "TestExpiredManagementRequests": 42,
            "TestCancelledHTTPInitialization": 3,
            "TestWorkerInterruption": 4,
            "TestDatabaseWaitCancellation": 4,
            "TestMigrationRollbackAtEachStep": 7,
            "TestLargeDeadlineHistory": 1,
            "TestUploadDisconnect": 2,
            "TestTransientProviderResponses": 12,
            "TestWriteReplyLost": 1,
            "TestPlacementModel": 4,
            "TestTemporaryResourceFailures": 6,
            "TestPartialSeeker": 1,
            "TestNativeFramesAndProfiles": 3,
            "TestBurstConversions": 2,
            "TestCancelledFactoryWaiter": 1,
            "TestImageInputBudget": 6,
            "TestEffectiveWorkerPolicy": 1,
            "TestReconcileOutcomes": 3,
            "TestClientContract": 1,
            "TestClientDetailedFields": 8,
            "TestOwnerHandle": 1,
            "TestConversionProgressPolicy": 3,
            "TestConversionVisibility": 1,
            "TestLibraryAdmission": 3,
            "TestLibraryBoundaries": 1,
            "TestScopedLibrary": 7,
            "TestLibraryCursorSurvivesChanges": 2,
            "TestLibraryCursorWalksEveryOrder": 5,
            "TestLibraryCursorRejectsForeignValues": 11,
            "TestLibraryItemsIdentifyOriginAndCurrentVariations": 1,
            "TestLibraryDownloadServesCurrentSource": 4,
            "TestLibraryVariationParity": 2,
            "TestClientLibraryLinks": 1,
            "TestUploadLimitDetails": 19,
            "TestFullSlotHasNoSizeMaximum": 1,
            "TestOriginSearchParity": 18,
            "TestWriterAdmission": 1,
            "TestMaintenanceParity": 66,
            "TestMaintenanceRace": 1,
            "TestPruneRechecksSelection": 3,
            "TestPruneRevisions": 1,
            "TestMixedDisks": 1,
            "TestPruneCommand": 1,
            "TestManagerBoundary": 8,
            "TestStarterPermissions": 14,
            "TestStarterWeb": 1,
            "TestStarterConfiguration": 1,
            "TestClientReadConstraints": 11,
            "TestBuiltInFileTypes": 1,
            "TestFileTypeMismatchesAreRejected": 15,
            "TestRenamedFilesKeepTheirType": 1,
            "TestConversionRepositoryParity": 2,
            "TestRebuildRace": 1,
            "TestRebuildAppliesNewRecipes": 1,
            "TestRebuildKeepsRecipesOfOtherSlots": 1,
            "TestRebuildKeepsPreviewsWithoutTheirTool": 1,
            "TestRebuildConfirmedAfterLostStatus": 1,
            "TestRebuildCommand": 1,
            "TestResponsiveImages": 1,
            "TestClientResponsiveResources": 1,
            "TestServicePreviews": 1,
            "TestVideoAndPDFPreviews": 4,
            "TestFFmpegMemoryLimits": 1,
            "TestPublicAddresses": 1,
            "TestInternalAddressesAreBlocked": 1,
            "TestProxySettingsAreIgnored": 1,
            "TestFetch": 1,
            "TestImport": 1,
            "TestEvents": 1,
            "TestFallbacks": 1,
        }
        counts = Counter(name.split("/", 1)[0] for _, name, _ in results)
        for group, count in expected.items():
            if counts[group] < count:
                raise RuntimeError(f"Expected at least {count} cases in {group}")
    print(f"{len(results)} Go cases passed without skips", flush=True)
    if env.get("NVL_GO_RESULTS"):
        with open(env["NVL_GO_RESULTS"], "x", newline="", encoding="utf-8") as file:
            csv.writer(file).writerows([("package", "case", "outcome"), *results])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("live", "herd", "release", "native"))
    mode = parser.parse_args().mode
    env = dict(os.environ)
    env["PYTHON"] = sys.executable
    if mode != "live" and not env.get("NVL_TEST_POSTGRES_DSN"):
        parser.error("Set NVL_TEST_POSTGRES_DSN to an isolated test database")
    if mode == "release":
        if not env.get("NVL_TEST_MAGICK"):
            parser.error("Set NVL_TEST_MAGICK to the worker executable")
        env["NVL_ENABLE_TEMP_CLUSTER"] = "1"
    if mode == "native":
        if not env.get("NVL_TEST_CLAMD") or not env.get("NVL_TEST_MAGICK"):
            parser.error("Set NVL_TEST_CLAMD and NVL_TEST_MAGICK")
        native_cases(env)
        return
    with ExitStack() as stack:
        clam = stack.enter_context(
            container(
                "clamd",
                3310,
                [
                    "--platform",
                    "linux/amd64",
                    "--user",
                    "clamav",
                    "--entrypoint",
                    "/bin/sh",
                    CLAMAV,
                    "-ec",
                    CLAMD,
                ],
                env,
            )
        )
        env["NVL_TEST_CLAMD"] = f"127.0.0.1:{clam}"
        if mode != "herd":
            key = secrets.token_hex(24)
            port = stack.enter_context(
                container(
                    "RustFS",
                    9000,
                    [
                        "--tmpfs",
                        "/data:rw,mode=1777",
                        "-e",
                        "RUSTFS_ACCESS_KEY=mediafixture",
                        "-e",
                        "RUSTFS_SECRET_KEY",
                        "-e",
                        "RUSTFS_CONSOLE_ENABLE=false",
                        RUSTFS,
                    ],
                    dict(env, RUSTFS_SECRET_KEY=key),
                )
            )
            env["NVL_TEST_RUSTFS_PORT"] = str(port)
            env["NVL_TEST_RUSTFS_KEY"] = key
        run(mode, env)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    main()
