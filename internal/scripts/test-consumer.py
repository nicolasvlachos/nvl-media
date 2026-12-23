"""Publish all three modules to a throwaway local proxy and install them in a clean app."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[2]
MODULE = "github.com/nicolasvlachos/nvl-media"
RELEASE = "v" + json.loads((ROOT / "docs/openapi.json").read_text())["info"]["version"]
PATHS = ("", "/adapters/laravel", "/adapters/s3")


def run(directory, *args):
    return subprocess.check_output(
        ["go", *args], cwd=directory, env=env, text=True
    ).strip()


def stage(tmp, suffix):
    source = ROOT / suffix.lstrip("/")
    name = MODULE + suffix
    dest = tmp / "proxy" / name / "@v"
    dest.mkdir(parents=True)
    metadata = tmp / "stage" / name
    metadata.mkdir(parents=True)
    # Stage only source and module metadata. Never copy a checkout's environment,
    # coverage results, nested modules, symlinks or local build artifacts.
    for directory, dirs, names in os.walk(source):
        path = Path(directory)
        dirs[:] = sorted(
            d for d in dirs if not d.startswith(".") and d != "vendor"
            and not (path / d / "go.mod").exists()
        )
        for filename in names:
            item = path / filename
            if item.is_symlink() or filename.startswith("."):
                continue
            if filename not in ("go.mod", "go.sum", "LICENSE") and item.suffix not in (
                ".go", ".sql", ".md", ".json", ".csv", ".py", ".sh", ".txt",
                ".ts", ".mts", ".mjs", ".css", ".html",
                ".png", ".gif", ".heic", ".mp4", ".webm", ".pdf",
            ):
                continue
            destfile = metadata / item.relative_to(source)
            destfile.parent.mkdir(exist_ok=True, parents=True)
            shutil.copyfile(item, destfile)
    if not (metadata / "LICENSE").exists():
        shutil.copyfile(ROOT / "LICENSE", metadata / "LICENSE")
    if suffix:
        run(
            metadata,
            "mod",
            "edit",
            "-dropreplace=" + MODULE,
            "-require=" + MODULE + "@" + VERSION,
        )
        # Resolve the staged core via the file proxy and include its real sums.
        run(metadata, "mod", "tidy")
    config = json.loads(run(metadata, "mod", "edit", "-json"))
    if config["Module"]["Path"] != name or config.get("Replace"):
        raise RuntimeError("Unexpected module path or replacement")
    if suffix and not any(
        dep["Path"] == MODULE and dep["Version"] == VERSION
        for dep in config["Require"]
    ):
        raise RuntimeError("Adapter is missing the exact staged core requirement")
    mod = (metadata / "go.mod").read_text()
    (dest / "list").write_text(VERSION + "\n")
    (dest / (VERSION + ".info")).write_text(
        json.dumps({"Version": VERSION, "Time": "2026-12-21T00:00:00Z"})
    )
    (dest / (VERSION + ".mod")).write_text(mod)
    with zipfile.ZipFile(dest / (VERSION + ".zip"), "x", zipfile.ZIP_DEFLATED) as z:
        prefix = name + "@" + VERSION + "/"
        for item in sorted(metadata.rglob("*")):
            if item.is_file():
                z.writestr(prefix + item.relative_to(metadata).as_posix(), item.read_bytes())


def bundle(tmp, output):
    proxy = tmp / "proxy"
    with zipfile.ZipFile(output, "x", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(proxy.rglob("*")):
            if path.is_file():
                z.write(path, "proxy/" + path.relative_to(proxy).as_posix())


def check(tmp):
    for suffix in PATHS:
        stage(tmp, suffix)
    app = tmp / "consumer"
    app.mkdir()
    run(app, "mod", "init", "example.com/consumer")
    for suffix in PATHS:
        run(app, "mod", "edit", "-require=" + MODULE + suffix + "@" + VERSION)
    (app / "main.go").write_text(
        f"""package main
import (
    "{MODULE}/media"
    laravel "{MODULE}/adapters/laravel"
    store "{MODULE}/adapters/s3"
    "{MODULE}/media/httpmedia"
    "{MODULE}/media/processor"
    mediaweb "{MODULE}/media/web"
)
func main() {{
    var _ media.StorageChecker = (*store.Store)(nil)
    _ = media.Config{{Observe: func(media.Observation){{}}}}
    _ = mediaweb.Manager
    var _ media.Processor = processor.Previews{{Image: processor.Magick{{}}}}
    _ = (*media.Service).For
    _ = (*media.Service).SearchLibrary
    _ = (*laravel.Package).WithClientAPI
    if len(httpmedia.APIEndpoints()) != 21 || len(httpmedia.ClientEndpoints()) != 4 || laravel.Configure(laravel.Options{{}}) == nil {{
        panic("consumer contract changed")
    }}
}}
"""
    )
    run(app, "mod", "tidy")
    run(app, "mod", "verify")
    run(app, "run", "-mod=readonly", ".")
    for suffix in PATHS:
        item = json.loads(
            run(app, "list", "-mod=readonly", "-m", "-json", MODULE + suffix)
        )
        if item.get("Replace") or item["Version"] != VERSION:
            raise RuntimeError("Consumer used an unexpected dependency")
        print(item["Path"], item["Version"], "installed without replacements")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group()
    action.add_argument("--bundle", type=Path, help="Write a verified local proxy ZIP")
    args = parser.parse_args()
    VERSION = RELEASE
    env = dict(os.environ, GOWORK="off", GOFLAGS="", GOTOOLCHAIN="local")
    with tempfile.TemporaryDirectory(prefix="nvl-release-") as directory:
        tmp = Path(directory).resolve()
        cache = Path(run(ROOT, "env", "GOMODCACHE")) / "cache/download"
        # The staged modules are private to this process. Third-party dependencies
        # use the existing download cache and the caller's normal module proxy.
        sources = [
            (tmp / "proxy").as_uri(),
            cache.as_uri(),
            run(ROOT, "env", "GOPROXY"),
        ]
        env.update(
            GOMODCACHE=str(tmp / "cache"),
            GOPROXY=",".join(sources),
            GONOPROXY="none",
            GONOSUMDB=MODULE,
        )
        try:
            check(tmp)
            if args.bundle:
                bundle(tmp, args.bundle)
        finally:
            run(tmp, "clean", "-modcache")
