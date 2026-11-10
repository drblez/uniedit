#!/usr/bin/env python3
"""Аварийная приёмка: реальные Btrfs/worker/Qt и fault-injection контрактов."""
from __future__ import annotations
import sys
if __name__ == '__main__' and not __package__:
    sys.path.pop(0)
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / 'scripts'))
from metrics import environment, linux_snapshot
from scenarios.editor import run
from scenarios.native_apply import terminate


def process_identity(pid: int):
    """Наблюдает идентичность собственного процесса без чтения его содержимого.

    Args:
        pid: Ранее созданный/наблюдённый PID дерева приложения.
    Returns:
        Пара start ticks/state либо None после выхода; PID reuse различается ticks.
    """
    try:
        text = Path(f'/proc/{pid}/stat').read_text()
        fields = text[text.rindex(')') + 2:].split()
        return fields[19], fields[0]
    except (FileNotFoundError, ProcessLookupError):
        return None


def crash_stage(binary: Path, env: dict, reports: Path, name: str, expected: int) -> dict:
    """Запускает helper, подтверждает crash point и выход всех наблюдённых owners.

    Args:
        binary: Qt driver; env: изолированный профиль и stage.
        reports/name: Каталог/имя фактического лога; expected: ожидаемый exit code.
    Returns:
        Код выхода, число наблюдённых процессов и время полного освобождения.
    Raises:
        ValueError: Неверный crash point, неполный owner exit либо timeout.
    """
    path = reports / (name + '.log')
    identities = {}
    with path.open('w') as output:
        child = subprocess.Popen([str(binary), '-test.run=^TestCrashProjectionFixture$', '-test.v', '-test.timeout=35s'],
                                 cwd=ROOT, env=env, stdout=output, stderr=output)
        deadline = time.monotonic() + 40
        try:
            while child.poll() is None:
                if time.monotonic() > deadline:
                    raise ValueError('Зависший crash helper')
                try:
                    for pid in linux_snapshot(child.pid)['pids']:
                        identity = process_identity(pid)
                        if identity:
                            identities[pid] = identity[0]
                except ProcessLookupError:
                    pass
                time.sleep(.01)
            if child.returncode != expected:
                raise ValueError(f'{name}: exit {child.returncode}, ожидается {expected}; см. {path}')
        finally:
            if child.poll() is None:
                terminate(child)
    started = time.monotonic()
    while True:
        live = []
        for pid, ticks in identities.items():
            now = process_identity(pid)
            if now and now[0] == ticks and now[1] not in {'Z', 'X', 'x'}:
                live.append(pid)
        if not live:
            break
        if time.monotonic() - started > 5:
            raise ValueError('Не подтверждён выход собственного worker после crash')
        time.sleep(.02)
    text = path.read_text()
    if expected == 86 and 'NATIVE_CRASH_POINT=' + env['UNIEDIT_CRASH_STAGE'] not in text:
        raise ValueError('Процесс не достиг подтверждённого native crash point')
    if len(identities) < 5:
        raise ValueError('Не наблюдались GUI и четыре workers')
    return {'status': 'PASS', 'exit_code': expected, 'observed_processes': len(identities),
            'owners_exit_s': time.monotonic() - started, 'log': path.name}


def main() -> int:
    """Пишет resilience.json; неподтверждённый исход всегда FAIL, возвращает 1."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--build', type=Path, required=True)
    parser.add_argument('--binary', type=Path, required=True)
    args = parser.parse_args()
    build, binary = args.build.resolve(), args.binary.resolve()
    reports = build / 'reports'
    report = {'schema': 1, 'environment': environment(), 'checks': [],
              'filesystems': {'Btrfs': 'actual-current-host', 'NTFS': 'contract-only',
                              'ext4': 'contract-only', 'APFS': 'contract-only'}}
    env = os.environ.copy()
    env.update(UNIEDIT_TEST_WORKER=str(build / 'bin/uniedit-worker'), UNIEDIT_TEST_LOCAL_DIR=str(build),
               QT_QPA_PLATFORM='offscreen', QT_QPA_PLATFORMTHEME='generic', QT_STYLE_OVERRIDE='Fusion', QT_IM_MODULE='compose')
    try:
        for name, command in [
            ('resilience-domain', ['go', 'test', '-count=1', '-race', './internal/session', './internal/worker', './internal/highlight', './internal/ui/qt']),
            ('resilience-storage', ['go', 'test', '-count=1', '-tags', 'integration', './integration',
                                   '-run', 'Save|Recovery|Recover|Export|Deadline|Worker|ScopeResume|Manifest|Catalogue'])]:
            log = reports / (name + '.log')
            started = time.monotonic()
            print('Проверка: ' + name, flush=True)
            with log.open('w') as output:
                subprocess.run(command, cwd=ROOT, env=env, stdout=output, stderr=output, check=True, timeout=600)
            report['checks'].append({'id': name, 'status': 'PASS', 'duration_s': time.monotonic()-started, 'log': log.name})
        pattern = '^(TestWALFlusherContinuesDuringModalDialog|TestDesktopModalIMEProtectsWithinFiveSeconds|TestDesktopShutdownDuringDerivedStylingRestoresDirtyRoot|TestDesktopCloseCancelsPreparingBase|TestDesktopCloseCancelDiscardSave|TestResultExportDesktopRestartAfterPanelClose|TestDamagedStyleCacheDisablesColorAndKeepsEditing)$'
        report['checks'].append({'id': 'resilience-qt', **run(binary, pattern, env, reports, 'resilience-qt', 240)})
        for stage in ['apply', 'rollback']:
            with tempfile.TemporaryDirectory(prefix='native-crash-', dir=build) as base:
                Path(base, 'source.txt').write_bytes(b'original\n')
                env['UNIEDIT_CRASH_PROFILE'] = base
                for step, expected in [('seed', 0), (stage, 86), ('verify', 0)]:
                    env['UNIEDIT_CRASH_STAGE'] = step
                    name = 'crash-' + stage + '-' + step
                    print('Проверка: ' + name, flush=True)
                    report['checks'].append({'id': name, **crash_stage(binary, env, reports, name, expected)})
                measurement = [line.split('RECOVERY_MEASUREMENT=', 1)[1] for line in
                               (reports / ('crash-' + stage + '-verify.log')).read_text().splitlines() if 'RECOVERY_MEASUREMENT=' in line]
                if len(measurement) != 1:
                    raise ValueError('Нет фактического измерения восстановления')
                report['checks'][-1]['measurement'] = json.loads(measurement[0])
        report['status'] = 'PASS'
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status='FAIL', reason=str(exc))
    (reports / 'resilience.json').write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n')
    print(json.dumps({'status': report['status'], 'reason': report.get('reason', '')}, ensure_ascii=False))
    return 0 if report['status'] == 'PASS' else 1


if __name__ == '__main__':
    raise SystemExit(main())
