#!/usr/bin/env python3
"""Публикует проверенный установщик Windows в GitHub Releases."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import subprocess

import build as builder


def _api(path: str, data: dict | None = None, method: str = "GET", missing: bool = False) -> dict | None:
    """Выполняет GitHub API через gh, возвращая JSON либо разрешённый 404."""
    command = ["gh", "api", path, "--method", method]
    if data is not None:
        command += ["--input", "-"]
    result = subprocess.run(command, input=json.dumps(data) if data is not None else None,
                            text=True, capture_output=True, timeout=180)
    if result.returncode:
        if missing and "HTTP 404" in result.stderr:
            return None
        raise OSError("GitHub API: " + result.stderr.strip())
    return json.loads(result.stdout)


def _verified_assets(release: dict, files: list[Path]) -> bool:
    """Проверяет серверные SHA-256 всех ожидаемых assets, исключая частичный выпуск."""
    assets = {a["name"]: a for a in release.get("assets", [])}
    return all(p.name in assets and assets[p.name].get("digest") == "sha256:" + builder.digest(p) for p in files)


def _successful_run(runs: list[dict], commit: str) -> dict | None:
    """Выбирает завершённый PASS точного commit из выдачи нужного workflow.

    Args:
        runs: Метаданные GitHub; список не меняется.
        commit: Полный SHA тега.
    Returns:
        Первый completed/success push/dispatch run либо None; queued/failure
        и чужие SHA не допускаются. Фильтр status=success API может запаздывать.
    """
    return next((run for run in runs if run.get("head_sha") == commit
                 and run.get("status") == "completed" and run.get("conclusion") == "success"
                 and run.get("event") in {"push", "workflow_dispatch"}), None)


def main() -> int:
    """Публикует установщик проверенного коммита, создавая отсутствующий тег."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--commit", help="Коммит успешной сборки для автоматического создания тега")
    parser.add_argument("--directory", type=Path, required=True)
    parser.add_argument("--download-tested-run", action="store_true")
    args = parser.parse_args()
    try:
        if not re.fullmatch(r"[\w.-]+/[\w.-]+", args.repo) or not args.tag.startswith("v"):
            raise ValueError("Неверный repository/tag")
        version = builder.validate_version(args.tag[1:])
        directory = args.directory.resolve()
        base = "repos/" + args.repo
        commit = _api(base + "/commits/" + (args.commit or args.tag))["sha"]
        if args.download_tested_run:
            runs = _api(base + "/actions/workflows/windows.yml/runs?head_sha=" + commit + "&per_page=20")
            tested = _successful_run(runs["workflow_runs"], commit)
            if tested is None:
                raise ValueError("Нет успешного Windows CI для точного коммита тега")
            directory.mkdir(parents=True, exist_ok=True)
            subprocess.run(["gh", "run", "download", str(tested["id"]), "--repo", args.repo,
                            "--name", "uniedit-windows-installer-" + commit, "--dir", str(directory)], check=True, timeout=600)
            print("Tested Windows run: " + str(tested["id"]))
        report = json.loads((directory / "installer.json").read_text(encoding="utf-8"))
        expected_name = "UniEdit-" + version + "-windows-amd64-setup.exe"
        if (report.get("status") != "PASS" or report.get("scope") != "windows-installer"
                or report.get("install_uninstall") != "PASS" or report.get("installed_input") != "PASS" or report.get("installed_open") != "PASS" or report.get("version") != version
                or report.get("installer") != expected_name or report.get("commit") != commit):
            raise ValueError("Installer не прошёл gate указанной версии")
        installer = directory / expected_name
        checksum = installer.with_suffix(".exe.sha256")
        digest = builder.digest(installer)
        if report.get("sha256") != digest or checksum.read_text(encoding="utf-8").strip() != digest + "  " + installer.name:
            raise ValueError("Installer изменён после проверки")
        files = [installer, checksum]
        tag = _api(base + "/git/ref/tags/" + args.tag, missing=bool(args.commit))
        if tag is not None and args.commit and _api(base + "/commits/" + args.tag)["sha"] != commit:
            raise ValueError("Тег указывает на другой коммит")
        release = _api(base + "/releases/tags/" + args.tag, missing=True)
        if release is not None and not release["draft"]:
            if not _verified_assets(release, files):
                raise ValueError("Опубликованный release отличается; требуется новая версия")
            print(release["html_url"])
            return 0
        if release is None:
            release = _api(base + "/releases", {"tag_name": args.tag, "target_commitish": commit, "name": "UniEdit " + args.tag,
                           "body": (directory / "RELEASE-NOTES.md").read_text(encoding="utf-8"),
                           "draft": True, "prerelease": "-" in version}, "POST")
        # Draft допускает повторную загрузку после сетевого сбоя; публичный
        # release появляется только после проверки обоих серверных digest.
        subprocess.run(["gh", "release", "upload", args.tag, *map(str, files), "--repo", args.repo, "--clobber"],
                       check=True, timeout=600)
        release = _api(base + "/releases/" + str(release["id"]))
        if not _verified_assets(release, files):
            raise ValueError("GitHub не подтвердил SHA-256 release assets")
        release = _api(base + "/releases/" + str(release["id"]), {"draft": False, "prerelease": "-" in version}, "PATCH")
        print(release["html_url"])
        return 0
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        print(str(exc))
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
