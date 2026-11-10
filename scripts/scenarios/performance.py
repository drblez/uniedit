#!/usr/bin/env python3
"""Последовательная общая приёмка SC-002–006/013–016 на текущем хосте."""
import sys
if __name__ == '__main__' and not __package__:
    sys.path.pop(0)
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time
ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / 'scripts'))
from metrics import environment


def main() -> int:
    """Запускает реальные профили без конкурентных сборок, сохраняет performance.json.

    Returns:
        0 после всех PASS, 1 при первом отказе с сохранением завершённых измерений.
    """
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--build', type=Path, required=True)
    parser.add_argument('--fixtures', type=Path, required=True)
    parser.add_argument('--binary', type=Path, required=True)
    args=parser.parse_args()
    build, fixtures, binary=args.build.resolve(), args.fixtures.resolve(), args.binary.resolve()
    reports=build/'reports'
    report={'schema':1, 'environment':environment(), 'cache_state':'warm; not evicted', 'concurrent_builds':False, 'checks':[], 'status':'RUNNING'}
    target=reports/'performance.json'
    try:
        for name in ['search','browse','filters','indexing','color_fallback','native_apply','regexp']:
            command=[sys.executable, str(ROOT/'scripts'/('profile-regexp.py' if name=='regexp' else 'scenarios/'+name+'.py')), '--build',str(build)]
            if name!='regexp':
                command+=['--binary',str(binary)]
                if name!='color_fallback': command+=['--fixtures',str(fixtures)]
            print('Профиль: '+name, flush=True)
            started=time.monotonic()
            with (reports/('performance-'+name+'.log')).open('w') as output:
                subprocess.run(command,cwd=ROOT,env=os.environ.copy(),stdout=output,stderr=output,check=True,timeout=8000)
            filename={'color_fallback':'color-fallback','native_apply':'native_apply','regexp':'regexp-profile'}.get(name,name)+'.json'
            component=json.loads((reports/filename).read_text())
            if component.get('status')!='PASS': raise ValueError('Не подтверждён PASS '+name)
            report['checks'].append({'id':name,'status':'PASS','duration_s':time.monotonic()-started,'report':filename,'sha256':hashlib.sha256((reports/filename).read_bytes()).hexdigest()})
            target.write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
        report.update(status='PASS', artifact_sha256={p.name:hashlib.sha256(p.read_bytes()).hexdigest() for p in [binary,build/'bin/uniedit-worker']})
    except (OSError,ValueError,subprocess.SubprocessError) as exc:
        report.update(status='FAIL',reason=str(exc))
    target.write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
    print(json.dumps({'status':report['status'],'reason':report.get('reason','')},ensure_ascii=False))
    return 0 if report['status']=='PASS' else 1


if __name__=='__main__':
    raise SystemExit(main())
