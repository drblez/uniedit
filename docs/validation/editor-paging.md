# Перелистывание без очистки окна

Проверено 2026-11-09 на текущем Linux x86_64 хосте, Qt 6.12.0,
Go 1.27.3. Использованы синтетические файлы и изолированные профили.

## Изменение поведения

Режим просмотра и Scintilla держат прежнюю страницу видимой, пока следующая полностью
не готова. Частично полученный текст не показывается, надпись «Загрузка…»
не заменяет документ. При ошибке подготовки остаётся прежний текст.
Scintilla переключает готовый документ вместе с выделением, курсором и прокруткой.

Перемещение внутри загруженного окна сохраняет объект `Document` в Scintilla. При переходе
за его границы PageUp/PageDown ищет строки одним проходом, а не повторяет чтение
для каждой строки. Короткие фрагменты просмотра передаются пакетами до 256 КиБ;
Windowed-проекция передаётся одной ограниченной порцией. Число строк страницы
больше не определяет число синхронных ABI подтверждений.

## Результаты

`TestPagingKeepsLocalDocumentAndSwitchesWholePages` использует файл 4 096 000
байт, бюджет 16 МиБ и реальные Qt события клавиатуры. Три локальные стрелки
сохраняют Document; 100 PageDown пересекают границы окон без изменения корня
и ревизия, затем 10 PageUp двигают курсор назад. Время измерено от отправки
клавиши до подтверждения действия контроллером; это не измерение вывода кадра
монитором. Проверяемый бюджет: p95 ≤ 100 мс, максимум ≤ 1000 мс.

| Интерфейс | PageDown | Смены Document | p95 | Максимум |
|---|---:|---:|---:|---:|
| offscreen/Fusion | 100 | 11 | 94,267 мс | 117,682 мс |
| видимый Wayland | 100 | 12 | 93,857 мс | 109,575 мс |

Native `pendingPageNeverClearsVisiblePixels` сравнивает изображения viewport
до и во время задержки 80 мс: они совпадают побитно. Незавершённая страница
и неверный UTF-8 не меняют видимый текст. После Finish видна целая новая страница.
`visibleDocumentSurvivesPendingAndRejectedProjection` проверяет сохранение
Document pointer, текста и выделения Scintilla до завершения, в том числе
после отказа следующей проекции.

Обычная набор тестов C++, ASan/LSan и UBSan: в каждой 12 наборов, 81 passed.
Регрессии редактирования и повторного сохранения, полный и частичный буферы, состояния проекции
и общей подсветки прошли. тесты Go, vet, Staticcheck и проверки гонок затронутых
пакетов прошли. В integration прогоне с проверкой гонок поиск сначала получил отказ допуска
из-за неактуального измерения памяти на фоне sanitizer-сборок; отдельный повтор
без этой нагрузки прошёл. Сообщений о гонка данных не было.

Отчёты в `build/reports`: `paging-integration-final.log`, `paging-wayland.log`,
`paging-find-race-recheck.log`, `paging-race.log`, `paging-integration-race.log`,
`native-all-none.json`, `native-all-address.json`, `native-all-undefined.json`.

## Повторение

После пересборки архива библиотек C++ тестовая программа Go нужно пересобрать с `-a`, поскольку
кэш Go не отслеживает изменения внешних архивов.

```sh
. build/env.sh
export UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker"
export UNIEDIT_TEST_LOCAL_DIR="$PWD/build"
go test -a -c -tags integration -o build/bin/paging-qt.test ./integration/qt
build/bin/paging-qt.test -test.run='^TestPagingKeepsLocalDocumentAndSwitchesWholePages$' -test.v
UNIEDIT_QT_NATIVE=1 build/bin/paging-qt.test -test.run='^TestPagingKeepsLocalDocumentAndSwitchesWholePages$' -test.v
python3 scripts/test-native.py --build build --suite all --headless
```

Второй запуск требует доступа к текущему Wayland-сеансу. Windows/macOS в этой
проверке не запускались.
