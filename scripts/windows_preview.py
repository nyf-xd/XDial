"""Build/verify the portable Windows x64 preview from the checked-out release source."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import tempfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DESKTOP = "cmd/xdial-desktop/main_windows.go"
MARKER = "packaging/windows-preview/README.txt"
PROGRAMS = {
    "XDial-Preview.exe": "xdial-preview",
    "app/xdial-desktop.exe": "xdial-desktop",
    "app/xdial-service.exe": "xdial-service",
}
WINDOWS_TAGS = "with_gvisor,with_utls"
TAG = re.compile(r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}(?:-beta\.[1-9][0-9]*)?")
SHA = re.compile(r"[0-9a-f]{40}")


def go_toolchain(repository: Path) -> str:
    for line in (repository / "go.mod").read_text("utf-8").splitlines():
        if line.startswith("go "):
            return "go" + line.split()[1]
    raise ValueError("go.mod has no go directive")


def expected_at(repository: Path, ref: str) -> bool:
    # Historical tags without the desktop keep their original contract. Once
    # it lands, later deletions must fail the build instead of silently
    # dropping Windows from releases.
    git = ["git", "-C", str(repository)]
    return bool(subprocess.check_output([*git, "log", "-1", "--format=%H", ref, "--", DESKTOP]).strip())


def asset_name(tag: str) -> str:
    if not TAG.fullmatch(tag):
        raise ValueError(f"invalid release tag: {tag}")
    return f"XDial-Windows-x64-Preview-{tag}.zip"


def metadata(tag: str, commit: str) -> dict:
    if not SHA.fullmatch(commit):
        raise ValueError("invalid source commit")
    return {"tag": tag, "commit": commit, "platform": "windows-amd64", "flavor": "unsigned-preview"}


def verify(directory: Path, tag: str, commit: str) -> None:
    name = asset_name(tag)
    path = directory / name
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if (directory / (name + ".sha256")).read_text("ascii").splitlines() != [f"{digest}  {name}"]:
        raise ValueError(f"wrong checksum or filename for {name}")
    with zipfile.ZipFile(path) as archive:
        names = archive.namelist()
        required = {*PROGRAMS, "README.txt", "LICENSE.txt", "BUILD.json", "notices/Go-LICENSE.txt"}
        if (len(names) != len(set(names)) or not required.issubset(names)
                or any(n not in required and not re.fullmatch(r"notices/[A-Za-z0-9_.+-]+\.txt", n) for n in names)):
            raise ValueError("unexpected or missing Windows preview payload")
        if json.loads(archive.read("BUILD.json")) != metadata(tag, commit):
            raise ValueError("Windows preview built for another tag or commit")
        if archive.testzip() is not None:
            raise ValueError("damaged Windows preview ZIP")
        # Check the Go build stamps of the exact binaries we are promoting.
        with tempfile.TemporaryDirectory() as scratch:
            for entry, package in PROGRAMS.items():
                exe = Path(scratch) / Path(entry).name
                exe.write_bytes(archive.read(entry))
                info = subprocess.check_output(["go", "version", "-m", str(exe)], text=True)
                required_lines = {"path\tgithub.com/kafeifei/xdial/cmd/" + package,
                                  "build\tGOOS=windows", "build\tGOARCH=amd64",
                                  "build\tvcs.revision=" + commit, "build\tvcs.modified=false"}
                if not required_lines.issubset(line.strip() for line in info.splitlines()):
                    raise ValueError(f"{entry} is not a clean Windows x64 build from {commit}")


def build(directory: Path, tag: str) -> None:
    name = asset_name(tag)
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    # The data plane embeds sing-box (gVisor stack, uTLS) and must be built
    # with the exact toolchain go.mod declares: newer toolchains re-enable
    # json/v2 aliases this dependency set does not compile against.
    env = {**os.environ, "GOOS": "windows", "GOARCH": "amd64", "CGO_ENABLED": "0",
           "GOFLAGS": "", "GOWORK": str(ROOT / "build/patched-go/xdial.work"),
           "GOTOOLCHAIN": go_toolchain(ROOT)}
    directory.mkdir(parents=True, exist_ok=True)
    # Only allowlisted payloads enter the archive; never zip a previous build directory.
    with tempfile.TemporaryDirectory() as scratch:
        temp = Path(scratch)
        payload = {"README.txt": ROOT / MARKER, "LICENSE.txt": ROOT / "LICENSE",
                   "notices/Go-LICENSE.txt": Path(subprocess.check_output(
                       ["go", "env", "GOROOT"], env=env, text=True).strip()) / "LICENSE"}
        packages = []
        for entry, package in PROGRAMS.items():
            binary = temp / Path(entry).name
            target = "./cmd/" + package
            flags = ["-ldflags=-H=windowsgui"] if package == "xdial-preview" else []
            subprocess.run(["go", "build", "-trimpath", "-buildvcs=true", "-tags", WINDOWS_TAGS,
                            *flags, "-o", str(binary), target],
                           env=env, cwd=ROOT, check=True)
            payload[entry] = binary
            packages.append(target)
        deps = subprocess.check_output(["go", "list", "-deps", "-f",
            "{{if .Module}}{{.Module.Path}}|{{.Module.Dir}}{{end}}", *packages], env=env, cwd=ROOT, text=True)
        for line in sorted(set(deps.splitlines()) - {""}):
            module, folder = line.split("|", 1)
            if Path(folder).resolve() == ROOT:
                continue
            licenses = [p for p in Path(folder).iterdir() if p.is_file()
                        and p.name.lower().startswith(("license", "licence", "copying", "notice", "copyright"))]
            if not licenses:
                raise ValueError("no license for linked module " + module)
            for license_file in licenses:
                payload["notices/" + module.replace("/", "_") + "_" + license_file.name + ".txt"] = license_file
        path = directory / name
        with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            archive.writestr("BUILD.json", json.dumps(metadata(tag, commit)) + "\n")
            for entry, source in sorted(payload.items()):
                archive.write(source, entry)
        (directory / (name + ".sha256")).write_bytes(
            f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {name}\n".encode("ascii"))
    verify(directory, tag, commit)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("expected")
    for operation in ("build", "verify"):
        p = sub.add_parser(operation)
        p.add_argument("directory", type=Path)
        p.add_argument("tag")
        if operation == "verify":
            p.add_argument("commit")
    args = parser.parse_args()
    if args.command == "expected":
        print("true" if expected_at(ROOT, "HEAD") else "false")
    elif args.command == "build":
        build(args.directory.resolve(), args.tag)
    else:
        verify(args.directory, args.tag, args.commit)
