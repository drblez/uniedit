# Подготовка среды UniEdit

Правила среды актуализированы 2026-11-08 по конституции 3.0.0: обязательные
проверки на текущем хосте, отдельные стенды Linux/Windows/macOS не требуются.
Даты и результаты ранее выполненных прогонов ниже сохранены.

Дата: 2026-11-07. Конституция: 2.0.0. Проверяется фаза 1
`specs/001-uniedit-editor/tasks.md`; это не приёмка приложения.

## T001 — Go-модуль и инструменты

Созданы `go.mod` и `go.sum`. Прямые зависимости: x/sys 0.49.0,
x/text 0.43.0; Staticcheck 0.8.2 закреплён директивой `tool`.
Зависимости P2 не подключены. Официальный Go 1.27.3 получен через
механизм Go toolchain; системный Go `1.27.3-X:nodwarf5` не подменяет
его при проверках проекта. Все кэши находятся в `build/cache/`.

Окружение команд:

```sh
export GOTOOLCHAIN=go1.27.3
export GOPATH="$PWD/build/cache/gopath"
export GOMODCACHE="$PWD/build/cache/gomod"
export GOCACHE="$PWD/build/cache/gobuild"
```

| Проверка | Фактический результат |
|----------|-----------------------|
| `go version` | `go version go1.27.3 linux/amd64`, код 0 |
| `go mod download all` | Код 0, `go.sum` создан |
| `go mod verify` | `all modules verified`, код 0 |
| `go list -m all` | Закреплённые версии разрешены, код 0 |
| `go get -tool honnef.co/go/tools/cmd/staticcheck@v0.8.2` | Код 0; добавлены транзитивные зависимости инструмента |
| `go tool staticcheck -version` | `staticcheck 2026.2.2 (0.8.2)`, код 0 |

Go test/vet/staticcheck исходников пока неприменимы: пакетов приложения ещё нет.
Проверка версии инструмента не заменяет анализ будущего Go-кода.

## T002 — исключения Git

Создан корневой `.gitignore` для сборки, кэшей, двоичных/промежуточных файлов,
Python, локальной среды и загружаемых исходников Scintilla/Lexilla.
Архивы воспроизводятся по манифесту; лицензии и сведения о происхождении
сохраняются отдельно и отслеживаются Git.

`git check-ignore` подтвердил исключение `build/reports/quality.json`,
`build/cache/gomod/marker`, `testdata/generated/large.log`
и `.specify/feature.json`. Для `spec.md`, `tasks.md` и `go.mod`
исключений нет. `git diff --check` завершился с кодом 0.

## T003/T004 — закреплённые исходники и исправленный SDK

Хеши всех пяти компонентов из манифеста и инструмента CMake сверены с загруженными
архивами. Qt и CMake дополнительно сверены с официальными файлами SHA-256.
Лицензии сохранены в `third_party/licenses/`; QScintilla не подключён.
`python3 scripts/prepare-deps.py` проверил архивы, версии и деревья исходников,
применил четыре исправления Core5Compat с адаптациями только контекста.
Добавляемые/удаляемые непустые строки сверены с официальными diff.

Команды подготовки локального Core5Compat:

```sh
build/tools/cmake-4.4.5-linux-x86_64/bin/cmake -S build/deps/sources/qt5compat -B build/deps/qt5compat-build -G 'Unix Makefiles' -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$PWD/build/deps/qt" -DQT_BUILD_EXAMPLES=OFF -DQT_BUILD_TESTS=ON -DQT_BUILD_TESTS_BY_DEFAULT=OFF -DCMAKE_DISABLE_FIND_PACKAGE_Qt6Quick=TRUE
build/tools/cmake-4.4.5-linux-x86_64/bin/cmake --build build/deps/qt5compat-build --target Core5Compat tst_qxmlsimplereader --parallel 2
DESTDIR="$PWD/build/deps/qt" build/tools/cmake-4.4.5-linux-x86_64/bin/cmake --install build/deps/qt5compat-build --prefix /usr
QT_QPA_PLATFORM=offscreen QTEST_ENVIRONMENT=ci build/deps/qt5compat-build/tests/auto/core5/sax/qxmlsimplereader/tst_qxmlsimplereader -o build/reports/qt5compat-sax.txt,txt
```

Все команды завершились с кодом 0. После разрешения локальных тестовых TCP-сокетов
результат SAX suite: **1866 успешных, 0 ошибок, 1 пропусков**. Пропущен официальный
тест `valueLongerThanIntMaxDoesNotCrash`, требующий минимум 4 ГиБ: он **не считается
пройденным**. Проверка GUI/IME и приёмка приложения этим запуском не подтверждаются.
Приложение не использует Qt XML API для пользовательских документов.

SDK составной: системные Qt Core/Gui/Widgets 6.12.0 плюс локально собранный
Core5Compat в `build/deps/qt/usr`. Пути, хеши библиотек, qmake, патчей и дерева
исходников сохранены в `third_party/qt-build.json`. Системные пакеты не менялись.
Среда разработки и обязательных проверок — Omarchy Linux (семейство Arch),
GCC 16.2.1. По указанию от 2026-11-08 отдельный дистрибутив не требуется.
Предупреждение GCC при сборке `QBinaryJson::fromBinaryData` сохранено как риск
неиспользуемого приложением API; собственные сборки не скрывают предупреждения.
CMake предупредил о Unix Makefiles вместо рекомендованного Ninja; сборка и
перечисленные тесты завершились успешно.

## T007 — контрольные данные

```sh
python3 -m unittest discover -s scripts/tests -p test_fixtures.py -v
python3 scripts/make-fixtures.py --output build/fixtures/small --profile small
python3 scripts/check-fixtures.py --input build/fixtures/small
python3 scripts/make-fixtures.py --output build/fixtures/acceptance --profile acceptance
python3 scripts/check-fixtures.py --input build/fixtures/acceptance
```

Результат: 8 тестов проходят; малый профиль — 41 файл/1563 байта, acceptance —
49 файлов/**18 597 545 499 байт**, оба проверены с кодом 0. Контрольная физическая
память — 8 250 978 304 байта; файл больше памяти имеет размер 8 ГиБ.
SC-004 проверен как набор данных: 1 ГиБ, 1 048 576 строк по 1024 байта,
1 000 000 `ERROR`, 100 контрольных позиций. Это не измерение поиска приложения.
Также созданы 4-ГиБ журнал и LF-файл, 100-МиБ ASCII/CP866 строки, два 64-МиБ
документа с разной плотностью строк, все кодировки/BOM/EOL и ошибки JSON/XML/сеанса.

Отдельный воспроизводящий тест обнаружил ложный PASS для пустого манифеста;
после проверки полноты профиля тот же тест проходит. Проверены повреждение файла,
ссылка, повторная запись, неполная запись и сохранение исходной строки ошибки JSONL.

## T005/T006 — сборка и проверка окружения

`python3 scripts/build.py --mode release --output build --emit-env sh --native-only`
завершился с кодом 0: созданы статические `libScintillaEditBase.a` и `liblexilla.a`.
Qt остаётся динамическим; WidgetGen не использован, `EXPORT_IMPORT_API` пуст.
Хеши артефактов и версии сохранены в `build/reports/build.json`.
Режим `native-only` проверяет имеющиеся компоненты C++, а не сборку приложения.
При отсутствии обоих `cmd/*/main.go` обычная сборка завершается ошибкой.

После `. ./build/env.sh` получен официальный `go1.27.3`.
`pkg-config --libs uniedit-lex` не содержит Qt; Qt связывается только через
отдельный `uniedit-ui.pc`. Указанный в окружении локальный Core5Compat имеет
приоритет. Сериализация PowerShell проверена модульно; запуск на Windows не выполнен.
11 проверок `test_build.py` проходят: неверные версии/хеши/состав исправлений,
изменённый манифест, конфликт MinGW/MSVC, различающиеся цели компиляторов,
кавычки/пробелы/подстановка команд в shell и PowerShell.

## T008 — инфраструктура измерений

Созданы `scripts/metrics.py` и `scripts/acceptance.py`. RSS включает корневой
процесс и его потомков; сохраняются период и сырые выборки. UI p95 считается
по методу ближайшего ранга только при ≥100 конечных неотрицательных пробах.
Первое/повторное чтение отмечается `--cache-state cold|warm`, непроверенный кэш —
`unverified`. Для performance последнее не позволяет получить PASS.
Сценарии передают JSON с непустым перечнем проверок `{id, status}`; любая
непройденная проверка, неверный код выхода или неполные измерения исключают PASS.
Сценарии измеряют PID приложения через `RssSampler`, а не память Python-контроллера.

Пять модульных проверок проходят. Реальный Linux-сборщик измерил собственный
Python-процесс: 5 выборок, наблюдавшийся пик 14 331 904 байта; это только проверка
сборщика, не показатель приложения. Нереализованный suite даёт NOT_RUN/код 2.
Windows/macOS сборщики ещё не запускались на целевых системах.

## T009 — Qt Test и санитайзеры

```sh
python3 scripts/test-native.py --build build --suite all --headless
python3 scripts/test-native.py --build build --suite all --headless --sanitizer address
python3 scripts/test-native.py --build build --suite all --headless --sanitizer undefined
```

Каждый отдельный запуск: **4 успешных, 0 ошибок, 0 пропусков**, код 0. Проверены
Qt event loop/QSignalSpy/принадлежность GUI-потоку и доступность Core5Compat codec.
JSON и полные журналы находятся в `build/reports/`. Тестовый профиль изолирован;
headless использует offscreen/generic/Fusion, сохраняя пользовательские настройки.
Первый ASan-запуск выявил удерживаемые GTK/fontconfig данные из системной темы;
после изоляции headless-профиля ASan проходит без подавлений и отключения утечек.
LeakSanitizer запускался вне ptrace-песочницы. Нативный ввод/IME/GPU этим не проверены.

Итог Python-проверок: `python3 -m unittest discover -s scripts/tests -v` —
**24 теста**, код 0. `git diff --check` — код 0.

## Граница подтверждённой готовности

Фаза 1 (T001–T009) завершена. Исходники приложения, его тесты и платформенная
приёмка этим отчётом не подтверждены. Контрольные списки требований не изменялись.
Отмена подготовки: удалить только локальные артефакты `build/`; конфигурация
и пакеты пользовательской системы не менялись.
