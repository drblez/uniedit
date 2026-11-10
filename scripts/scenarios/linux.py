#!/usr/bin/env python3
"""Нативная приёмка Linux: собственное окно, package runtime и выход owners."""
from __future__ import annotations
import sys
if __name__=='__main__' and not __package__: sys.path.pop(0)
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
ROOT=Path(__file__).resolve().parents[2]
sys.path.insert(0,str(ROOT/'scripts'))
from metrics import environment, RssSampler, linux_snapshot
from scenarios.resilience import process_identity
from scenarios.native_apply import terminate


def native_run(binary: Path, env: dict, reports: Path) -> dict:
    """Проверяет окно реального display и завершение всех наблюдённых процессов.

    Args:
        binary: Актуальный test driver; env: Native Qt с поставочным runtime/worker.
        reports: Каталог фактических stdout/RSS и численных результатов.
    Returns:
        PASS, число процессов, пик и сырые RSS пробы, метод ввода.
    Raises:
        ValueError: Нет фактического PASS либо остался живой owner.
    """
    pattern='^(TestDesktopEditsWholeRootAndSavesTwice|TestDesktopOpensCLIAndDropWithRealWorkersAndKeepsTabsAfterFileErrors|TestDesktopCloseCancelDiscardSave|TestDesktopModalIMEProtectsWithinFiveSeconds|TestDesktopShutdownDuringDerivedStylingRestoresDirtyRoot)$'
    identities={}
    started=time.monotonic()
    with (reports/'linux-native.log').open('w') as output:
        child=subprocess.Popen([str(binary),'-test.v','-test.run='+pattern,'-test.timeout=150s'],cwd=ROOT,env=env,stdout=output,stderr=output)
        sampler=RssSampler(child.pid).start()
        try:
            while child.poll() is None:
                if time.monotonic()-started>160: raise ValueError('Зависший native process')
                try:
                    for pid in linux_snapshot(child.pid)['pids']:
                        identity=process_identity(pid)
                        if identity: identities[pid]=identity[0]
                except ProcessLookupError: pass
                time.sleep(.02)
            if child.returncode!=0: raise ValueError('Native Qt FAIL; см. linux-native.log')
        finally:
            if child.poll() is None: terminate(child)
            rss=sampler.stop()
    deadline=time.monotonic()+5
    while True:
        live=[pid for pid,ticks in identities.items() if (value:=process_identity(pid)) and value[0]==ticks and value[1] not in {'Z','X','x'}]
        if not live: break
        if time.monotonic()>deadline: raise ValueError('Остался worker/процесс с открытыми ресурсами')
        time.sleep(.02)
    if len(identities)<5: raise ValueError('Не наблюдались GUI и четыре workers')
    (reports/'linux-native-rss.json').write_text(json.dumps(rss,indent=2)+'\n')
    return {'status':'PASS','duration_s':time.monotonic()-started,'observed_processes':len(identities),
            'live_owned_processes':0,'peak_rss_bytes':rss['peak_rss_bytes'], 'rss':'linux-native-rss.json',
            'input_method':'Qt events/clipboard/drop/QInputMethodEvent on actual display; no physical-input claim'}


def main() -> int:
    """Пишет linux-native.json; отсутствие display/неизвестный исход — FAIL."""
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--build',type=Path,required=True)
    parser.add_argument('--package',type=Path,required=True)
    parser.add_argument('--binary',type=Path,required=True)
    args=parser.parse_args()
    build,package,binary=args.build.resolve(),args.package.resolve(),args.binary.resolve()
    reports=build/'reports'
    report={'schema':1,'environment':environment(),'headless':False,'physical_keyboard':'NOT_RUN','system_ime_daemon':'NOT_RUN','checks':[]}
    try:
        if not os.environ.get('DISPLAY') and not os.environ.get('WAYLAND_DISPLAY'): raise ValueError('Нет доступного display')
        manifest=json.loads((package/'package-manifest.json').read_text())
        import hashlib
        for item in manifest['files']:
            path=package/item['path']
            if not path.is_relative_to(package) or hashlib.sha256(path.read_bytes()).hexdigest()!=item['sha256']:
                raise ValueError('Нарушен package manifest')
        env=os.environ.copy()
        env.update(LD_LIBRARY_PATH=str(package/'qt/lib'),QT_PLUGIN_PATH=str(package/'qt/plugins'),
                   QT_QPA_PLATFORM_PLUGIN_PATH=str(package/'qt/plugins/platforms'),UNIEDIT_QT_NATIVE='1',
                   UNIEDIT_TEST_WORKER=str(package/'bin/uniedit-worker'),UNIEDIT_TEST_LOCAL_DIR=str(build))
        if env.get('QT_QPA_PLATFORM') in {'offscreen','minimal'}: env.pop('QT_QPA_PLATFORM')
        with tempfile.TemporaryDirectory(prefix='package-native-',dir=build) as temporary:
            env.update(XDG_STATE_HOME=str(Path(temporary)/'state'),XDG_CONFIG_HOME=str(Path(temporary)/'config'),XDG_CACHE_HOME=str(Path(temporary)/'cache'))
            for flag in ['--help','--version','--check-runtime']:
                subprocess.run([str(package/'uniedit'),flag],cwd=temporary,env=env,check=True,timeout=15,capture_output=True)
                report['checks'].append({'id':'package-'+flag[2:],'status':'PASS'})
            report['checks'].append({'id':'actual-native-qt',**native_run(binary,env,reports)})
        report['status']='PASS'
    except (OSError,ValueError,subprocess.SubprocessError) as exc:
        report.update(status='FAIL',reason=str(exc))
    (reports/'linux-native.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
    print(json.dumps({'status':report['status'],'reason':report.get('reason','')},ensure_ascii=False))
    return 0 if report['status']=='PASS' else 1


if __name__=='__main__':
    raise SystemExit(main())
