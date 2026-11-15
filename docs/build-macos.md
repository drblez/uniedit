# Сборка на macOS с установленным Qt

Нужны Go 1.27.3, Python 3.11+, Clang из Xcode Command Line Tools, make,
pkg-config и установленный Qt 6 с Core, Gui, Widgets, Core5Compat и Qt Test.
Проверенный комплект: macOS 13.5.1 x86_64, Apple Clang 14.0.3,
Python 3.14.5, Go 1.27.3 и MacPorts `qt67-qtbase` / `qt67-qt5compat` 6.7.3.

Команды выполняются из корня репозитория. `go` должен указывать на Go 1.27.3.
Для Go, распакованного в `build/tools/_go`, сначала выполните:

```sh
export PATH="$PWD/build/tools/_go/bin:$PATH"
```

## Подготовка и сборка

```sh
python3.14 scripts/prepare-deps.py --download --components scintilla lexilla
python3.14 scripts/build.py --qt-prefix /opt/local/libexec/qt6 --output build/macos --mode release --jobs 4
. build/macos/env.sh
build/macos/bin/uniedit --check-runtime
build/macos/bin/uniedit -- файл.txt
```

`--qt-prefix` задаёт каталог с `bin/qmake`. Для другого расположения Qt замените
только этот путь. При другом имени Python используйте установленный Python 3.11+.
Повторная сборка выполняется той же командой `scripts/build.py`.

Сценарий проверяет архивы и локальные исправления Scintilla и Lexilla,
собирает статические библиотеки и оба приложения. Параметры Qt берутся из qmake;
файлы pkg-config для библиотек Qt в формате `.framework` создаются автоматически. Версия приложения
читается из `VERSION`. Локальные пути пользователя в исходниках не требуются.

Результаты: `build/macos/bin/uniedit`, `build/macos/bin/uniedit-worker`,
окружение `build/macos/env.sh` и отчёт `build/macos/reports/build.json`.
Файл окружения сохраняет выбранные Go и Qt для последующих проверок.

## Проверки

```sh
. build/macos/env.sh
python3.14 -m unittest discover -s scripts/tests
python3.14 scripts/test-native.py --build build/macos --qt-prefix /opt/local/libexec/qt6 --suite interface_fonts --headless
```

Проверка 2026-11-15: оба приложения собраны в отдельной копии исходников без
готовых библиотек и прежнего локального сценария. `--check-runtime` завершился
с кодом 0; прошли 44 проверки средств сборки и 7 тестов настроек шрифтов Qt.

Сборка с `--qt-prefix` использует установленный Qt. Подготовка комплекта Qt 6.12
с подтверждёнными исправлениями для выпуска описана в [основной инструкции](../README.md#сборка-и-запуск).
Создание и подпись `.app` — отдельный этап [упаковки](validation/macos.md#bundle-и-интерфейс).
