#!/usr/bin/env python3
"""Build and install one Tgbot LaunchAgent for the current macOS user."""

import argparse
import json
import os
from pathlib import Path
import plistlib
import shlex
import shutil
import subprocess
import sys
import tempfile
import time


def publish(path, content, mode):
    with tempfile.TemporaryDirectory(dir=path.parent) as staging:
        tmp = Path(staging) / path.name
        tmp.write_bytes(content)
        tmp.chmod(mode)
        tmp.replace(path)


def bootstrap(domain, plist):
    last = None
    for attempt in range(10):
        result = subprocess.run(["launchctl", "bootstrap", domain, plist],
                                capture_output=True, text=True)
        if result.returncode == 0:
            return
        last = result
        if result.returncode != 5 or attempt == 9:
            break
        time.sleep(0.25)
    raise subprocess.CalledProcessError(last.returncode, last.args,
                                        output=last.stdout, stderr=last.stderr)


def go_toolchain_root(command, environment, goos, goarch):
    configured_root = subprocess.run(
        [command, "env", "GOROOT"], capture_output=True, text=True,
        env=environment, check=True,
    ).stdout.strip()
    candidates = [Path(configured_root)] if configured_root else []

    executable = shutil.which(command, path=environment.get("PATH"))
    if executable:
        binary_root = Path(executable).resolve().parent.parent
        candidates.extend((binary_root, binary_root / "libexec"))

    tool = Path("pkg") / "tool" / f"{goos}_{goarch}" / "compile"
    checked = set()
    for candidate in candidates:
        root = candidate.resolve()
        if root in checked:
            continue
        checked.add(root)
        if (root / tool).is_file():
            return root
    raise SystemExit(f"Could not locate the Go {goos}/{goarch} compiler for {command}")


def wrapper(binary, config, environment, testing):
    command = ["/usr/bin/env"]
    if testing:
        command.append("-i")
    command.extend(f"{key}={value}" for key, value in environment.items())
    command.append(str(binary))
    return f'''#!/bin/sh
set -eu
umask 077
config={shlex.quote(str(config))}
for arg do
    case "$arg" in
        -config|--config|-config=*|--config=*|-data-dir|--data-dir|-data-dir=*|--data-dir=*)
            echo 'This command uses a fixed profile. Choose tgbot-production or tgbot-test.' >&2
            exit 2 ;;
    esac
done
case "${{1-}}" in
    ''|-*) set -- --config "$config" --allow-empty "$@" ;;
    *) action=$1
       shift
       set -- "$action" --config "$config" "$@" ;;
esac
exec {shlex.join(command)} "$@"
'''.encode()


def install(profile):
    home = Path.home()
    base = home / "Library/Application Support/Tgbot"
    testing = profile == "test"
    root = base / profile
    data = root / "data"
    config = root / "bots.json"
    binary = root / "bin" / ("tgbot-test" if testing else "tgbot")
    launcher = home / "bin" / f"tgbot-{profile}"
    label = f"com.tgbot.{profile}"
    plist = home / "Library/LaunchAgents" / f"{label}.plist"
    profile_home = base / "test-home" if testing else home
    for directory in (base, root, binary.parent, data, data / "credentials", data / "workspaces",
                      root / "logs", profile_home, launcher.parent, plist.parent):
        if directory.is_symlink() and directory.is_relative_to(base):
            raise SystemExit(f"Expected private profile directory at {directory}")
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    if config.exists():
        loaded_cfg = json.loads(config.read_text())
        if loaded_cfg.get("dataDir") != str(data):
            raise SystemExit(f"Expected dataDir {data} in {config}")
        if testing and "webApp" not in loaded_cfg:
            loaded_cfg["webApp"] = {"listen": "127.0.0.1:8766"}
            publish(config, (json.dumps(loaded_cfg, indent=2) + "\n").encode(), 0o600)
    else:
        initial_cfg = {"dataDir": str(data), "bots": []}
        if testing:
            initial_cfg["webApp"] = {"listen": "127.0.0.1:8766"}
        initial = json.dumps(initial_cfg, indent=2)
        publish(config, (initial + "\n").encode(), 0o600)

    environment = {
        "HOME": str(profile_home),
        "PATH": f"/opt/homebrew/bin:/usr/local/bin:{home}/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
        "LANG": "en_US.UTF-8",
        "TGBOT_PROFILE_DIR": str(root),
    }
    if testing:
        environment["CODEX_HOME"] = str(home / ".codex")
        environment["CLAUDE_CONFIG_DIR"] = str(profile_home / ".claude")
        environment["CODEBUDDY_CONFIG_DIR"] = str(profile_home / ".codebuddy")
        environment["PI_CODING_AGENT_DIR"] = str(home / ".pi/agent")
        environment["TMPDIR"] = str(root / "tmp")
        (root / "tmp").mkdir(mode=0o700, exist_ok=True)

    agent = {
        "Label": label,
        "ProgramArguments": [str(launcher)],
        "WorkingDirectory": str(root),
        "RunAtLoad": True,
        "KeepAlive": True,
        "StandardOutPath": str(root / "logs/tgbot.log"),
        "StandardErrorPath": str(root / "logs/tgbot.log"),
    }
    repo = Path(__file__).resolve().parents[1]
    machine = os.uname().machine
    goarch = {"arm64": "arm64", "x86_64": "amd64"}.get(machine)
    if goarch is None:
        raise SystemExit(f"Unsupported macOS architecture {machine}")
    go_command = os.getenv("TGBOT_GO", "go")
    build_env = dict(os.environ, CGO_ENABLED="0", GOOS="darwin", GOARCH=goarch)
    build_env["GOROOT"] = str(go_toolchain_root(go_command, build_env, "darwin", goarch))
    with tempfile.TemporaryDirectory(dir=binary.parent) as staging:
        built = Path(staging) / binary.name
        subprocess.run([go_command, "build", "-trimpath", "-ldflags=-s -w",
                        "-o", built, "./cmd/tgbot"], cwd=repo, check=True,
                       env=build_env)
        built.chmod(0o700)
        built.replace(binary)
    publish(launcher, wrapper(binary, config, environment, testing), 0o700)
    subprocess.run([launcher, "list"], stdout=subprocess.DEVNULL, check=True)
    publish(plist, plistlib.dumps(agent), 0o600)
    domain = f"gui/{os.getuid()}"
    service = f"{domain}/{label}"
    loaded = subprocess.run(["launchctl", "print", service], capture_output=True)
    if loaded.returncode == 0:
        subprocess.run(["launchctl", "bootout", service], check=True)
    bootstrap(domain, plist)
    print(f"Installed {launcher} ({service})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", choices=["production", "test"])
    if sys.platform != "darwin" or os.getuid() == 0:
        parser.error("Run as the logged-in macOS user")
    os.umask(0o077)
    install(parser.parse_args().profile)
