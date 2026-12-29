# Windows-инструменты под Wine на текущем Linux-хосте

Комплект установлен 2026-11-12 в `build/windows/`. Он использует собственный
Wine prefix и отдельные каталоги SDK, сборки и кэша. Системная установка Wine
потребовала пароль администратора; вместо неё развёрнут локальный официальный
пакет Arch с проверенной подписью Peter Jung. Системный PATH и `~/.wine`
не изменялись. Правила установки проверены по
[навыку omarchy](/home/drblez/.codex/skills/omarchy/SKILL.md).

## Установленный состав

| Инструмент | Версия / назначение |
| --- | --- |
| Wine | 11.20, локальный пакет Arch/Omarchy |
| Go для Windows amd64 | 1.27.3, официальный ZIP, проверен SHA-256 из go.dev |
| Python для Windows amd64 | 3.14.0, embedded ZIP с python.org |
| Qt для Windows MinGW | 6.12.0: QtBase, QtTools, Core5Compat, Qt Test и plugins |
| MinGW-w64 | GCC 15.1.0, posix/seh/msvcrt, согласован с `qconfig.pri` Qt |
| Прежний MinGW-w64 | GCC 13.1.0, сохранён отдельно для прежнего SDK |
| mingw32-make | 4.4.1, из комплекта MinGW 15.1 |
| CMake для Windows | 4.4.5, проверен официальный SHA-256 |
| Ninja для Windows | 1.13.2, проверен SHA-256 release asset |
| pkgconf для Windows | 3.0.10, официальный MSI распакован локально, проверен SHA-256 |

Архивы, индексы загрузок и контрольные суммы лежат в
`build/windows/downloads/`. Windows `qmake.exe` использует локальный `qt.conf`;
prefix в `.pc` исправлен с пути машины сборки на установленный SDK.
У embedded Python добавлен путь к `scripts`, чтобы работали импорты общих
модулей сборки и упаковки. PowerShell для прямого запуска Python-скриптов
в этом окружении не требуется.

Core5Compat собран заново Windows-компилятором из
`build/deps/sources/qt5compat` с четырьмя исправлениями CVE-2026-100140 из
`third_party/manifest.json`. Результат установлен в `build/windows/qt-compat`.
`build/windows/qt-build.json` содержит Windows-пути, хеши DLL/qmake,
происхождение исправлений и `windows_gcc_version: "15.1.0"`.
Linux inventory `third_party/qt-build.json` сохранён.

Для Qt выбран именно GCC 15.1: документация и установленный `qconfig.pri`
указывают эту версию. `Updates.xml` того же Qt-архива по-прежнему содержит
зависимость от MinGW 13.1; поэтому одной записи установщика metadata недостаточно.
Скрипт сборки сохраняет прежнюю проверку 13.1 для старых inventory и требует
точного совпадения версии для нового SDK.

Официальные источники: [Qt 6.12 для Windows](https://doc.qt.io/qt-6.12/windows.html),
[архив Qt MinGW](https://download.qt.io/online/qtsdkrepository/windows_x86/desktop/qt6_6120/qt6_6120_mingw/),
[MinGW 15.1](https://download.qt.io/online/qtsdkrepository/windows_x86/desktop/tools_mingw1510/),
[Go](https://go.dev/dl/), [Python](https://www.python.org/ftp/python/3.14.0/),
[CMake](https://github.com/Kitware/CMake/releases/tag/v4.4.5),
[Ninja](https://github.com/ninja-build/ninja/releases/tag/v1.13.2),
[pkgconf](https://github.com/pkgconf/pkgconf/releases/tag/pkgconf-3.0.10).

## Запуск

Из корня checkout:

```sh
python3 scripts/wine.py --check
python3 scripts/wine.py python.exe scripts/build.py \
  --output build/windows/product --mode release --jobs 2 --emit-env powershell
python3 scripts/wine.py build/windows/product/bin/uniedit.exe --check-runtime
```

Launcher задаёт Windows PATH, пути CGO/pkgconf, UTF-8 для Python и отдельный
inventory через `UNIEDIT_QT_SDK`. Он также выбирает Windows GOOS/GOARCH и Qt
platform, исключая унаследованные пути Linux плагины Qt и `.so`.
Он не требует загрузки Linux `build/env.sh`.
Песочница агента блокирует локальный сокет wineserver; при работе из агента
команда запускается с разрешённым выходом из песочницы. В обычном терминале
пользователя такого ограничения нет.

## Проверки и границы

Все девять Windows-инструментов проходят проверку запуска и версий:
`build/windows/toolchain-check.log`.
Исправленный Core5Compat успешно сконфигурирован, собран и установлен:
`qt-compat-configure.log`, `qt-compat-build.log`, `qt-compat-install.log`.
Хеши отдельного Windows SDK и разрешение Qt через Windows pkgconf проверены.

Полная сборка обоих приложений: **PASS**. Созданы
`build/windows/product/bin/uniedit.exe` и `uniedit-worker.exe`; `windeployqt`
разложил Qt DLL, plugins и согласованный MinGW runtime. После deployment
Core5Compat заменён именно проверенной исправленной DLL; совпадение её хеша
с `qt-compat/bin/Qt6Core5Compat.dll` подтверждено.
Отчёты: `build/windows/product-build.log` и
`build/windows/product/reports/build.json`.

Проверка загрузки с PATH, содержащим только каталог результата и Windows
system directories: **PASS**. `uniedit.exe --check-runtime` завершился с кодом 0.
Рабочий процесс запущен отдельно с `--role Bulk`, `--role Viewport`, `--role State`:
каждый выдал IPC `Hello` с ожидаемой ролью и штатно завершился по EOF с кодом 0.
Протокол и результаты записаны в `build/windows/runtime-smoke.json`;
сводный inventory установки — `build/windows/installation.json`.
Это проверка загрузки и старта, без полного сценария редактирования/сохранения.

Свежие Windows тестовые программы собраны из текущего checkout и запущены в Wine:

| Пакет | Верхнеуровневые проверки |
| --- | --- |
| `internal/source` | 57 PASS, 0 FAIL, 0 SKIP |
| `internal/session` | 26 PASS, 0 FAIL, 0 SKIP |
| `internal/platform` | 5 PASS, 6 FAIL, 0 SKIP |

Логи находятся в `build/windows/{source,session,platform}-tests.log`.
Отказы `platform` начинаются на защите служебного хранилища и подготовке
сохранения. Эти сообщения не устанавливают точную первопричину каждого отказа.
Проверки DACL, ADS и реального ReplaceFileW под Wine не считаются успешными;
production-защита и тесты не ослаблялись. В последующем
[нативном Windows CI](github-actions.md) четыре из этих шести сценариев прошли,
два теста сохранения отказали с ErrSaveAsRequired.

В подготовке исходников исправлены явное UTF-8 чтение/запись манифеста/lock и
единый порядок компонентов имён для источника hash. Последний проверен отдельным
тестом на Linux и Windows/Wine; существующие Linux source контрольные суммы сохраняются.
Python-контракты сборки/упаковки: 31 PASS на Linux.

Полная Windows-приёмка, системный IME и Windows desktop: **NOT_RUN**.
Нативные Windows/NTFS результаты дополнительно зафиксированы в отчёте GitHub CI.
Wine предоставляет дополнительную среду сборки и проверок на этом хосте,
со своими зарегистрированными результатами.
