#!/usr/bin/env python3
"""Поставка обоих бинарей, проверенного Qt runtime, plugins и лицензий."""
from __future__ import annotations
import argparse
import json
import os
from pathlib import Path
import plistlib
import re
import shutil
import subprocess
import sys
import build as builder
import check as quality_check
ROOT=Path(__file__).resolve().parents[1]


def copy_file(source: Path, destination: Path) -> None:
    """Копирует один runtime файл, отказывая при разных данных одного имени.

    Args:
        source: Проверенный обычный файл SDK/build.
        destination: Имя внутри новой поставки.
    Returns:
        None; разные существующие bytes дают ValueError, ошибки I/O не скрываются.
    """
    destination.parent.mkdir(parents=True,exist_ok=True)
    if destination.exists() and builder.digest(source)!=builder.digest(destination):
        raise ValueError('Коллизия runtime компонентов: '+destination.name)
    shutil.copy2(source,destination)


def inventory(directory: Path) -> list[dict]:
    """Возвращает полный упорядоченный состав с SHA-256 каждого обычного файла.

    Args:
        directory: Только созданный упаковщиком каталог поставки.
    Returns:
        Относительные пути, размеры и контрольные суммы, без секретов окружения.
    """
    return [{'path':str(p.relative_to(directory)), 'bytes':p.stat().st_size, 'sha256':builder.digest(p)}
            for p in sorted(directory.rglob('*')) if p.is_file() and p.name not in {'package-manifest.json','package-manifest.json.sig'}]


def linux_runtime(package: Path, sdk: dict) -> list[Path]:
    """Собирает транзитивные ELF зависимости и Qt plugins на текущем Linux.

    Args:
        package: Новый каталог поставки; sdk: Проверенное описание текущего Qt.
    Returns:
        Фактические пути зависимостей для лицензирования; glibc/loader остаются ОС.
    Raises:
        ValueError: Не разрешённая зависимость или непроверенный Core5Compat.
    """
    qmake=builder.sdk_path(ROOT,sdk['qmake']['path'])
    plugins=Path(subprocess.check_output([str(qmake),'-query','QT_INSTALL_PLUGINS'],text=True).strip())
    queue=list((package/'bin').iterdir())
    origins=[]
    for executable in queue:
        dynamic=subprocess.check_output(['readelf','-d',str(executable)],text=True)
        if '$ORIGIN/../qt/lib' not in dynamic:
            raise ValueError('Нет относительного ELF RPATH у '+executable.name)
    for group in ['platforms','imageformats','platforminputcontexts','xcbglintegrations',
                  'wayland-decoration-client','wayland-graphics-integration-client','wayland-shell-integration']:
        for source in sorted((plugins/group).glob('*.so')):
            target=package/'qt/plugins'/group/source.name
            copy_file(source,target)
            queue.append(target)
            origins.append(source)
    overrides={Path(lib['path']).name.split('.so')[0]+'.so.6':builder.sdk_path(ROOT,lib['path']) for lib in sdk['libraries']}
    seen=set()
    while queue:
        source=queue.pop(0)
        if source.resolve() in seen: continue
        seen.add(source.resolve())
        output=subprocess.check_output(['ldd',str(source)],text=True,stderr=subprocess.STDOUT)
        if 'not found' in output: raise ValueError('Не разрешены ELF зависимости '+source.name)
        for line in output.splitlines():
            match=re.match(r'\s*(\S+) => (/\S+) ',line)
            if not match: continue
            soname,path=match.groups()
            if soname in {'libc.so.6','libm.so.6','libpthread.so.0','libdl.so.2','librt.so.1','libresolv.so.2','libutil.so.1'}: continue
            origin=overrides.get(soname,Path(path))
            target=package/'qt/lib'/soname
            if not target.exists():
                copy_file(origin,target)
                origins.append(origin)
                queue.append(target)
    for lib in sdk['libraries']:
        soname=Path(lib['path']).name.split('.so')[0]+'.so.6'
        if builder.digest(package/'qt/lib'/soname)!=lib['sha256']:
            raise ValueError('Поставочный Qt отличается от проверенного SDK')
    (package/'bin/qt.conf').write_text('[Paths]\nPrefix=../qt\nLibraries=lib\nPlugins=plugins\n')
    (package/'uniedit').write_text('''#!/bin/sh
# Окружение относится только к этой поставке, глобальные настройки не меняются.
set -eu
uniedit_runtime=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
export LD_LIBRARY_PATH="$uniedit_runtime/qt/lib"
export QT_PLUGIN_PATH="$uniedit_runtime/qt/plugins"
export QT_QPA_PLATFORM_PLUGIN_PATH="$uniedit_runtime/qt/plugins/platforms"
exec "$uniedit_runtime/bin/uniedit" "$@"
''')
    (package/'uniedit').chmod(0o755)
    return origins


def licenses(package: Path, origins: list[Path]) -> None:
    """Включает лицензии static компонентов и host runtime с происхождением.

    Args:
        package: Новый каталог поставки.
        origins: Реальные пути bundled динамических компонентов текущего хоста.
    Returns:
        None; отсутствие обязательной лицензии/provenance останавливает упаковку.
    """
    # Руководство и примеры доступны рядом с установленным приложением.
    copy_file(ROOT/'docs/scripting/lua.md',package/'docs/lua.md')
    shutil.copytree(ROOT/'examples/lua',package/'scripts/examples',dirs_exist_ok=True)
    target=package/'licenses'
    target.mkdir(parents=True)
    for name,source in [('Scintilla',ROOT/'third_party/src/scintilla/License.txt'),
                        ('Lexilla',ROOT/'third_party/src/lexilla/License.txt'),
                        ('XPath',ROOT/'third_party/xpath/LICENSE'),
                        ('IBM-3270',ROOT/'native/ui/fonts/LICENSE.txt'),
                        ('IBM-3270-source',ROOT/'native/ui/fonts/SOURCE.json'),
                        ('XPath-patch',ROOT/'third_party/xpath/UNIEDIT-PATCH.md'),
                        ('Lua-patch',ROOT/'third_party/golua/UNIEDIT-PATCH.md')]:
        if not source.exists():
            candidates=list((ROOT/'third_party').rglob(source.name)) if name in {'Scintilla','Lexilla'} else []
            candidates=[p for p in candidates if name.lower() in str(p).lower()]
            if not candidates: raise ValueError('Не найдена обязательная лицензия '+name)
            source=candidates[0]
        copy_file(source,target/(name+'.txt'))
    goroot=Path(subprocess.check_output(['go','env','GOROOT'],text=True).strip())
    copy_file(goroot/'LICENSE',target/'Go.txt')
    for module in ['golang.org/x/sys','golang.org/x/text','github.com/arnodel/golua']:
        metadata=json.loads(subprocess.check_output(['go','list','-m','-json',module],cwd=ROOT,text=True))
        copy_file(Path(metadata['Dir'])/'LICENSE',target/(module.rsplit('/',1)[1]+'.txt'))
    gcc=Path('/usr/share/licenses/gcc/RUNTIME.LIBRARY.EXCEPTION')
    if sys.platform.startswith('linux') and gcc.is_file(): copy_file(gcc,target/'GCC-RUNTIME.LIBRARY.EXCEPTION')
    qt_source=ROOT/'third_party/licenses/qtbase'
    if not (qt_source/'LICENSES').exists(): raise ValueError('Нет LGPL/GPL текстов Qt')
    shutil.copytree(qt_source/'LICENSES',target/'Qt',dirs_exist_ok=True)
    qt_compat=ROOT/'third_party/licenses/qt5compat/LICENSES'
    shutil.copytree(qt_compat,target/'Core5Compat',dirs_exist_ok=True)
    provenance=[]
    if sys.platform.startswith('linux'):
        for origin in origins:
            result=subprocess.run(['pacman','-Qqo',str(origin)],capture_output=True,text=True,timeout=10)
            if result.returncode==0:
                owner=result.stdout.strip()
                source=Path('/usr/share/licenses')/owner
                if source.is_dir(): shutil.copytree(source,target/'runtime'/owner,dirs_exist_ok=True)
                provenance.append({'library':origin.name,'package':owner})
            elif 'build/deps/qt' not in str(origin):
                raise ValueError('Не установлено происхождение runtime '+origin.name)
        common=Path('/usr/share/licenses/common')
        if common.is_dir(): shutil.copytree(common,target/'runtime/common',dirs_exist_ok=True)
    (target/'runtime-provenance.json').write_text(json.dumps(provenance,ensure_ascii=False,indent=2)+'\n')
    copy_file(ROOT/'third_party/manifest.json',target/'manifest.json')
    sdk_inventory=builder.sdk_path(ROOT,os.environ.get('UNIEDIT_QT_SDK','third_party/qt-build.json'))
    copy_file(sdk_inventory,target/'qt-build.json')
    copy_file(ROOT/'third_party/xpath/go.mod',target/'xpath-go.mod')


def native_deploy(package: Path, sdk: dict) -> tuple[Path,list[Path]]:
    """Упаковывает Windows/macOS только на соответствующем native хосте.

    Args:
        package: Новый каталог поставки; sdk: Проверенный kit.
    Returns:
        Каталог обоих executables и список runtime origins.
    """
    tool_dir=builder.sdk_path(ROOT,sdk['qmake']['path']).parent
    if sys.platform=='win32':
        tool=tool_dir/'windeployqt.exe'
        for exe in ['uniedit.exe','uniedit-worker.exe']:
            subprocess.run([str(tool),'--release','--compiler-runtime','--no-translations','--dir',str(package/'bin'),str(package/'bin'/exe)],check=True,timeout=300)
        compat=next(lib for lib in sdk['libraries'] if lib['module']=='Core5Compat')
        source=builder.sdk_path(ROOT,compat['path'])
        shutil.copy2(source,package/'bin/Qt6Core5Compat.dll')
        return package/'bin',[]
    app=package/'UniEdit.app'
    executables=app/'Contents/MacOS'
    executables.mkdir(parents=True)
    for name in ['uniedit','uniedit-worker']: shutil.move(str(package/'bin'/name),executables/name)
    (package/'bin').rmdir()
    (app/'Contents/Info.plist').write_bytes(plistlib.dumps({'CFBundleExecutable':'uniedit','CFBundleName':'UniEdit','CFBundleIdentifier':'ru.drblez.uniedit','CFBundleVersion':'0.1.0','NSHighResolutionCapable':True}))
    subprocess.run([str(tool_dir/'macdeployqt'),str(app),'-executable='+str(executables/'uniedit-worker'),'-always-overwrite'],check=True,timeout=300)
    compat=next(lib for lib in sdk['libraries'] if lib['module']=='Core5Compat')
    name=Path(compat['path']).name
    candidates=sorted({p.resolve() for p in (app/'Contents/Frameworks').rglob(name)})
    if len(candidates)!=1:
        raise ValueError('Нет единственного Core5Compat в bundle')
    target=candidates[0]
    if not target.is_relative_to((app/'Contents/Frameworks').resolve()):
        raise ValueError('Framework ссылается за пределы bundle')
    before=subprocess.check_output(['otool','-L',str(target)],text=True).splitlines()[2:]
    shutil.copy2(builder.sdk_path(ROOT,compat['path']),target)
    # Исходные байты проверены validate_sdk. Relocation меняет load commands;
    # возвращаем проверенные bundle paths и сохраняем окончательные hash в manifest.
    relative=str(target.relative_to(app/'Contents/Frameworks'))
    subprocess.run(['install_name_tool','-id','@rpath/'+relative,str(target)],check=True,timeout=30)
    source_loads=subprocess.check_output(['otool','-L',str(target)],text=True).splitlines()[2:]
    deployed={Path(line.strip().split(' (')[0]).name:line.strip().split(' (')[0] for line in before}
    for line in source_loads:
        dependency=line.strip().split(' (')[0]
        relocated=deployed.get(Path(dependency).name)
        if relocated and relocated!=dependency:
            subprocess.run(['install_name_tool','-change',dependency,relocated,str(target)],check=True,timeout=30)
    final=subprocess.check_output(['otool','-L',str(target)],text=True)
    if str(ROOT) in final or str(builder.sdk_path(ROOT,sdk['base_prefix'])) in final:
        raise ValueError('В bundle осталась зависимость от build SDK')
    return executables,[]


def main() -> int:
    """Создаёт новую поставку из argv и проверяет хеши quality/SDK/состава.

    Returns:
        0 только при полном PASS; 1 при отказе с package.json. Существующие
        каталоги не стираются, подпись применяется только настроенным ключом.
    """
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--build',type=Path,required=True)
    parser.add_argument('--output',type=Path,required=True)
    args=parser.parse_args()
    build,package=args.build.resolve(),args.output.resolve()
    reports=build/'reports'
    report={'schema':1,'status':'RUNNING','platform':sys.platform,'signing':'NOT_CONFIGURED'}
    try:
        quality=json.loads((reports/'quality.json').read_text())
        if quality.get('status')!='PASS': raise ValueError('Упаковка требует полного quality PASS')
        if quality.get('source_sha256_after')!=quality_check.source_digest():
            raise ValueError('Исходники изменены после quality gate')
        for name in ['uniedit','uniedit-worker']:
            relative='bin/'+name+('.exe' if sys.platform=='win32' else '')
            if quality.get('artifact_sha256',{}).get(relative)!=builder.digest(build/relative):
                raise ValueError('Бинарь изменён после quality gate')
        sdk=builder.validate_sdk(ROOT)
        package.mkdir(parents=True,exist_ok=False)
        (package/'bin').mkdir()
        suffix='.exe' if sys.platform=='win32' else ''
        for name in ['uniedit','uniedit-worker']: copy_file(build/'bin'/(name+suffix),package/'bin'/(name+suffix))
        origins=linux_runtime(package,sdk) if sys.platform.startswith('linux') else native_deploy(package,sdk)[1]
        licenses(package,origins)
        manifest={'schema':1,'platform':sys.platform,'qt_version':sdk['qt_version'],'quality_source_sha256':quality['source_sha256'],
                  'system_requirements':'matching host libc/display drivers; supplied Qt dynamic runtime','files':inventory(package)}
        (package/'package-manifest.json').write_text(json.dumps(manifest,ensure_ascii=False,indent=2)+'\n')
        identity=os.environ.get('UNIEDIT_SIGN_IDENTITY')
        if identity:
            if sys.platform.startswith('linux'):
                subprocess.run(['gpg','--batch','--local-user',identity,'--detach-sign',str(package/'package-manifest.json')],check=True,timeout=60)
            elif sys.platform=='darwin':
                subprocess.run(['codesign','--force','--deep','--options','runtime','--sign',identity,str(package/'UniEdit.app')],check=True,timeout=120)
                subprocess.run(['codesign','--verify','--deep','--strict',str(package/'UniEdit.app')],check=True,timeout=30)
            else:
                for exe in ['uniedit.exe','uniedit-worker.exe']:
                    subprocess.run(['signtool','sign','/sha1',identity,'/fd','SHA256',str(package/'bin'/exe)],check=True,timeout=60)
            report['signing']='PASS'
        # Windows/macOS подпись меняет executables; Linux detached подпись
        # покрывает уже окончательный manifest, поэтому его повторно не пишем.
        if not sys.platform.startswith('linux'):
            manifest['files']=inventory(package)
            (package/'package-manifest.json').write_text(json.dumps(manifest,ensure_ascii=False,indent=2)+'\n')
        report.update(status='PASS',directory=str(package),files=len(manifest['files']),manifest_sha256=builder.digest(package/'package-manifest.json'))
    except (OSError,ValueError,subprocess.SubprocessError) as exc:
        report.update(status='FAIL',reason=str(exc))
    (reports/'package.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
    print(json.dumps(report,ensure_ascii=False))
    return 0 if report['status']=='PASS' else 1


if __name__=='__main__':
    raise SystemExit(main())
