#!/usr/bin/env python3
"""R-05: production Matcher, независимые P/n/r и budget одного worker вызова."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import time
ROOT = Path(__file__).resolve().parents[1]


def main() -> int:
    """Сохраняет 27 независимых P/n/r и четыре неблагоприятных R-05 набора проб; возвращает 1 при неполном профиле."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--build', type=Path, required=True)
    args = parser.parse_args()
    reports = args.build.resolve() / 'reports'
    report = {'schema': 1, 'complexity_bound': 'O(P*n*r)', 'scope': 'warm current host; measurements do not prove asymptotics', 'checks': []}
    try:
        env = os.environ.copy() | {'UNIEDIT_REGEXP_PROFILE': '1'}
        log = reports / 'regexp-profile.log'
        started = time.monotonic()
        with log.open('w') as output:
            subprocess.run(['go', 'test', '-count=1', '-v', './internal/search', '-run', '^TestRegexpCostProfile$'],
                           cwd=ROOT, env=env, stdout=output, stderr=output, check=True, timeout=180)
        values = [json.loads(line.split('REGEXP_MEASUREMENT ', 1)[1]) for line in log.read_text().splitlines() if 'REGEXP_MEASUREMENT ' in line]
        if len(values) != 31 or sum(v['case']=='independent-P-n-r' for v in values)!=27 or sum(v['case']=='R-05' for v in values)!=4 or any(v['observed_matches'] != [v['matches_per_call']]*3 for v in values):
            raise ValueError('Неполные P/n/r измерения')
        report['measurements'] = values
        report['duration_s'] = time.monotonic()-started
        log = reports / 'regexp-budgets.log'
        with log.open('w') as output:
            subprocess.run(['go', 'test', '-count=1', '-v', './internal/worker', '-run',
                            'TestRegexpBudgetIsSeparateFromIOAndPublicationCannotBeCancelledAway|TestSearchWithQuickCallsHasNoTotalThirtySecondDeadline|TestCancelRejectsNewPermitsAndLateResponsesCannotExtendGrace'],
                           cwd=ROOT, env=env, stdout=output, stderr=output, check=True, timeout=60)
        report.update(status='PASS', checks=[{'id':'independent-P-n-r', 'status':'PASS'}, {'id':'per-call-budget-no-total-cutoff', 'status':'PASS', 'log':log.name}])
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status='FAIL', reason=str(exc))
    (reports / 'regexp-profile.json').write_text(json.dumps(report, ensure_ascii=False, indent=2)+'\n')
    print(json.dumps({'status':report['status'], 'reason':report.get('reason','')}, ensure_ascii=False))
    return 0 if report['status']=='PASS' else 1


if __name__=='__main__':
    raise SystemExit(main())
