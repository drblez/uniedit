# Сборка на macOS с установленным Qt

Нужны Go 1.27.3, Python 3.11+, Clang из Xcode Command Line Tools, make,
pkg-config и установленный Qt 6 с Core, Gui, Widgets, Core5Compat и Qt Test.
В примере используется Qt 6.7.3 из пакетов MacPorts `qt67-qtbase` и
`qt67-qt5compat`.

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

Готовые программы находятся в `build/macos/bin/`, отчёт о сборке —
в `build/macos/reports/build.json`. Перед проверками подключите
`build/macos/env.sh`, чтобы использовать выбранные Go и Qt.

## Проверки

```sh
. build/macos/env.sh
python3.14 -m unittest discover -s scripts/tests
python3.14 scripts/test-native.py --build build/macos --qt-prefix /opt/local/libexec/qt6 --suite interface_fonts --headless
```

[Результаты проверок](validation/macos.md).

Сборка с `--qt-prefix` использует установленный Qt. Подготовка комплекта Qt 6.12
с подтверждёнными исправлениями для выпуска описана в [основной инструкции](development.md#сборка-и-запуск).
Создание и подпись `.app` — отдельный этап [упаковки](validation/macos.md#bundle-и-интерфейс).
