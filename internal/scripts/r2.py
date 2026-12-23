"""Opt-in R2 regression tests. Use only disposable test buckets."""

import argparse
import csv
import os
from pathlib import Path
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile

from live import ROOT, go_cases


def direct(env):
    directory = "test/integration/r2"
    with (ROOT / directory / "checks.csv").open(newline="", encoding="utf-8") as file:
        expected = {(r["scope"], r["case"]) for r in csv.DictReader(file)}
    rows = []
    for _, name, outcome in go_cases(directory, env, "^Test(R2|PathStyles|ConditionalWrites)$"):
        _, scope, case = name.split("/", 2)
        rows.append((scope, case, outcome))
    if len(rows) != 326 or {(s, c) for s, c, _ in rows} != expected:
        raise RuntimeError("Unexpected R2 case list")
    if env.get("NVL_R2_RESULTS"):
        with open(env["NVL_R2_RESULTS"], "x", newline="", encoding="utf-8") as file:
            csv.writer(file).writerows([("scope", "case", "outcome"), *rows])
    print("326 R2 cases passed without skips", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("direct", "herd", "cleanup"))
    parser.add_argument("--ledger", type=Path, help="Retry cleanup for a retained run")
    args = parser.parse_args()
    if (args.mode == "cleanup") != bool(args.ledger):
        parser.error("Use --ledger only with cleanup")
    for key in (
        "NVL_TEST_R2_ENV",
        "NVL_TEST_R2_PUBLIC_BUCKET",
        "NVL_TEST_R2_PRIVATE_BUCKET",
    ):
        if not os.getenv(key):
            parser.error(f"Set {key} for isolated R2 testing")
    if not Path(os.environ["NVL_TEST_R2_ENV"]).is_absolute():
        parser.error("Use an absolute R2 configuration path")

    with tempfile.TemporaryDirectory(prefix="nvl-r2-bin-") as directory:
        binary = Path(directory).resolve() / "check"
        subprocess.run(
            ["go", "build", "-mod=readonly", "-o", binary, "./cmd"],
            cwd=ROOT / "test/integration/r2",
            check=True,
        )
        if args.ledger:
            ledger = args.ledger.resolve()
            token = (ledger / "scope").read_text().strip()
        else:
            ledger = Path(tempfile.mkdtemp(prefix="nvl-r2-run-")).resolve()
            token = secrets.token_hex(16)
            (ledger / "scope").write_text(token)
        env = dict(
            os.environ,
            NVL_R2_LEDGER=str(ledger),
            NVL_R2_TOKEN=token,
            NVL_R2_CHECK=str(binary),
            PYTHON=sys.executable,
        )

        def control(mode):
            subprocess.run([binary, mode], env=env, check=True)

        started = False
        try:
            if not args.ledger:
                control("preflight")
                started = True
                if args.mode == "direct":
                    direct(env)
                else:
                    subprocess.run(
                        [sys.executable, "-B", "internal/scripts/live.py", "herd"],
                        cwd=ROOT,
                        env=env,
                        check=True,
                    )
        finally:
            if started or args.ledger:
                try:
                    control("cleanup")
                    control("verify")
                except BaseException:
                    print(
                        f"R2 cleanup incomplete. Retained ledger at {ledger}",
                        file=sys.stderr,
                    )
                    raise
            if not args.ledger:
                shutil.rmtree(ledger)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    main()
