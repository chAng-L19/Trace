#!/usr/bin/env python3
"""Compile once and run each Go test package in a separate delegated unit."""

import argparse
import fcntl
from dataclasses import asdict, dataclass
import json
import os
import shutil
from pathlib import Path
import subprocess
import tempfile
import time


@dataclass
class Result:
    package: str
    phase: str
    exit: int
    process_exit: int
    reason: str
    seconds: float
    log: str
    command: list[str]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--package", action="append", dest="packages")
    parser.add_argument("--run", default=".")
    parser.add_argument("--skip", default="")
    parser.add_argument("--race", action="store_true")
    parser.add_argument("--root-tests", action="store_true", help="run test binaries as root; compile as the caller")
    parser.add_argument("--timeout", default="35m")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    output = args.output.resolve()
    if output.is_relative_to(root):
        parser.error("--output must be outside the source directory")
    output.mkdir(parents=True, exist_ok=True)
    lock = (output / ".lock").open("a")
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    binaries = Path(tempfile.mkdtemp(prefix="bin-", dir=output))
    env = os.environ.copy()
    for key, value in {
        "GOMAXPROCS": "2", "GOFLAGS": "-mod=readonly -p=1",
        "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off",
        "GOMEMLIMIT": "1073741824", "TRACE_CONTROLLER_MEMORY_BYTES": "1342177280",
        "TRACE_EXEC_AGGREGATE_MEMORY_BYTES": "536870912",
        "TRACE_EXEC_MEMORY_BYTES": "134217728", "TRACE_EXEC_PIDS": "48",
        "TRACE_EXEC_AGGREGATE_PIDS": "256",
    }.items():
        env.setdefault(key, value)
    go = shutil.which("go", path=env["PATH"])
    if go is None:
        parser.error("go executable not found in PATH")
    listing = subprocess.run(
        [go, "list", "-f", '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{"\t"}}{{.Dir}}{{end}}',
         *(args.packages or ["./..."])], cwd=root, env=env, text=True, capture_output=True,
    )
    (output / "packages.log").write_text(listing.stdout + listing.stderr)
    listing.check_returncode()
    if not listing.stdout.strip():
        parser.error("no test packages matched")
    results: list[Result] = []

    def run(package: str, phase: str, command: list[str], cwd: Path) -> int:
        log = output / f"{package.replace('/', '-')}-{phase}.log"
        unit = ["sudo", "-n", "systemd-run", "--quiet", "--wait", "--pipe", "--collect",
                f"--uid={0 if phase == 'test' and args.root_tests else os.getuid()}", "-p", f"WorkingDirectory={cwd}",
                "-p", "MemoryMax=2G", "-p", "MemorySwapMax=0", "-p", "TasksMax=512"]
        if phase == "test":
            unit += ["-p", "Delegate=yes"]
        # Only test resources and frozen runtime paths cross the service boundary.
        forwarded = {
            "PATH", "HOME", "TMPDIR", "GOTOOLCHAIN", "GOPROXY", "GOSUMDB", "GOFLAGS",
            "GOPATH", "GOMODCACHE", "GOCACHE",
            "GOMAXPROCS", "GOMEMLIMIT", "PYTHONPATH", "PYTHONDONTWRITEBYTECODE", "LD_LIBRARY_PATH",
            "CLOAKBROWSER_BINARY_PATH", "CLOAKBROWSER_AUTO_UPDATE", "LIGHTPANDA_BINARY_PATH",
            "LIGHTPANDA_DISABLE_TELEMETRY", "TRACE_CONTROLLER_MEMORY_BYTES",
            "TRACE_CONTROLLER_PIDS", "TRACE_EXEC_AGGREGATE_MEMORY_BYTES",
            "TRACE_EXEC_AGGREGATE_PIDS", "TRACE_EXEC_MEMORY_BYTES", "TRACE_EXEC_PIDS",
            "TRACE_CAPACITY_MATRIX", "TRACE_CAPACITY_SOAK", "TRACE_CAPACITY_REPORT_DIR",
            "TRACE_SOAK_SECONDS", "TRACE_CONTROLLER_MEMORY_MATRIX", "TRACE_TEST_CGROUP_ROOT",
        }
        unit += [f"--setenv={key}={env[key]}" for key in sorted(forwarded) if key in env]
        if phase == "test":
            unit += ["/bin/sh", str(root / "scripts/exec-cgroup-isolated.sh")]
        started = time.monotonic()
        with log.open("w") as stream:
            proc = subprocess.run(unit + command, cwd=cwd, env=env, stdout=stream,
                                  stderr=subprocess.STDOUT)
        exit_code = proc.returncode
        reason = ""
        if phase == "test" and exit_code == 0:
            lines = log.read_text(errors="replace").splitlines()
            if not lines or lines[-1] != "PASS":
                reason = "missing_terminal_pass"
            elif "testing: warning: no tests to run" in lines:
                reason = "no_tests_matched"
            if reason:
                exit_code = 1
        row = Result(package, phase, exit_code, proc.returncode, reason, round(time.monotonic() - started, 3), str(log), command)
        results.append(row)
        (output / "results.json").write_text(json.dumps([asdict(r) for r in results], indent=2) + "\n")
        print(f"{phase} {package}: exit={row.exit} {row.seconds}s {log}", flush=True)
        if exit_code != 0:
            print("\n".join(log.read_text(errors="replace").splitlines()[-80:]), flush=True)
        return exit_code

    for line in listing.stdout.splitlines():
        if not line.strip():
            continue
        package, directory = line.split("\t")
        binary = binaries / (package.replace("/", "-") + ".test")
        compile_args = [go, "test", "-c", "-o", str(binary)]
        if args.race:
            compile_args.append("-race")
        if run(package, "compile", compile_args + [package], root) != 0:
            continue
        if not binary.is_file() or not os.access(binary, os.X_OK):
            results[-1].exit = 1
            results[-1].reason = "missing_test_binary"
            (output / "results.json").write_text(json.dumps([asdict(r) for r in results], indent=2) + "\n")
            continue
        test_args = [str(binary), "-test.v", "-test.parallel=1",
                     f"-test.run={args.run}", f"-test.timeout={args.timeout}"]
        if args.skip:
            test_args.append(f"-test.skip={args.skip}")
        run(package, "test", test_args, Path(directory))
    return int(any(row.exit != 0 for row in results))


if __name__ == "__main__":
    raise SystemExit(main())
