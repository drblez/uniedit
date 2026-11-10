# Полный поиск: выполнение области и восстановление — T070

Проверено 9 ноября 2026 года на текущем Linux x86_64 хосте, Go 1.27.3.
Это приёмка app/domain/worker слоя. Панель результатов и диалог полного поиска
подключаются в T071–T072, приёмка производительности US-02 остаётся в T076.

## Подтверждённое поведение

- `SearchScopeRunner` читает всю область current/opened/directory через
  `search.Job`. Готовый строковый индекс и предварительный проход текста не нужны.
  Номера исходных строк получаются при том же декодировании. Общего таймера поиска
  нет; отдельный тест Job моделирует 500 секунд работы без усечения.
- Открытые буферы читаются по immutable root/revision. Проверены два буфера,
  несохранённые правки и изменение текущего Editor после фиксации старого root.
  Production `OpenSearchRoot` прочитал protected metadata/base/add через настоящий
  Viewport worker и нашёл несохранённую UTF-16BE правку. Документ/история не изменены.
- Сквозной каталог с семью strict codecs в literal/regexp режимах дал ровно
  14 строк и 21 совпадение. UTF-32 явно пропущен; другие файлы обработаны.
  Directory walker удерживает один каталог, страницу до 64 имён и дисковую FIFO,
  не следует ссылкам и исключает собственный служебный каталог.
- Ошибка UTF-8 до первой строки и после 2000 полных строк сохраняет только
  подтверждённые порции, отбрасывает draft, записывает `InvalidEncoding` и
  продолжает следующий файл. Явные обычные отказы доступа/чтения перечисляются;
  deadline/IOStalled/неопределённый отказ writer не превращаются в успешный пропуск.
- Пути, выбранные codecs, версии и пропуски хранятся в дисковом Ledger. Source ID
  разрешается через фиксированный index за O(1), RAM массива всех путей нет.
- USR1 manifest совместно закрепляет ResultStore, Ledger, текущий file checkpoint
  и cursor области. Публикация происходит после Sync, не после draft MatchLine.
  Оборванный новый слот оставляет прежний manifest. Неопределённый writer запрещает
  слепой повтор Save.
- После физического выхода Bulk, Wait и смены поколения общий runner продолжил
  поиск с 128-й подтверждённой строки до 260-й без дублей/пропусков. Старый opaque
  handle отвергнут. При restart проверяется весь ранее обработанный raw префикс;
  во время живой операции он заново не перечитывается.
- Отдельный restart directory walker внутри второй страницы возобновился с
  90-го кандидата после проверки hash имён/типов. Изменённый hash отвергнут до
  callback. Queue head/tail относятся к той же durable manifest границе.
- Resume store проверяет весь metadata/index префикс до разрешения усечения;
  разрешение подтверждает выход прежнего owner и отсутствие pins за границей.
  Проверены отказы Shrink/Sync каждого файла и запрет усечения при отказе разрешения.
  Stateful worker разрешает Shrink только writable unsealed CacheObject, без роста;
  base/add/manifest/temp/source, readonly и sealed capabilities отклонены.

## Regexp и отмена

Проверка синтаксиса/оценка программы выполняется `PlanMatch` внутри compute gate
worker. Образец больше 256 КиБ передан через файловый ref и обработан полностью.
Контроллер допускает peak текста, stdlib captures и собственных draft кадров до
аллокаций; emit начинается после успешного terminal ответа. Callback смог обратиться
к тому же Bulk, что дополнительно проверяет отсутствие удержанного RPC/lock.

Полный app запуск с Cancel во время непрерываемого FindAll завершился за
**351,751 мс**, с Wait подтверждением и нулём опубликованных draft строк.
Отдельные MatchLine tests проверяют TimeLimit и повтор с большим бюджетом.
Настройка по умолчанию — 30 секунд на один regexp-вызов; общий срок не задан.
При IOStalled допуск RAM остаётся у pool до подтверждения выхода владельца.

## Отчёты

В `build/reports/`: `search-phase-core-integration.log`, `search-scope-real.log`,
`search-scope-resume-real.log`, `search-scope-failures-real.log`,
`search-root-worker.log`, `search-opened-scope.log`, `search-run-journal.log`,
`search-ledger-resume.log`, `result-store-resume.log`,
`search-quarantine-admission.log`, `search-go-all-current.log`,
`search-vet-current.log`, `search-staticcheck-current.log`, `search-race-current.log`.

Windows amd64 packages platform/worker/source/search/result прошли проверку сборки
с `-exec=/bin/true`; это не нативный запуск. На macOS arm64 pure Go source/search/
result собраны; platform/worker без cgo не собираются из-за существующего
`CollectMemory` на Darwin/Mach. Для них нативная сборка/проверка не подтверждена.
Недоступный SDK на этом хосте не заменяется заглушкой измерения памяти.

```sh
. build/env.sh
go build -o build/bin/uniedit-worker ./cmd/uniedit-worker
UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker" \
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" \
go test -tags=integration ./integration \
  -run '^(TestSearchScope|TestRemoteMatcher|TestDirectory|TestRegexp|TestResultResume|TestResultLedger)' -v -count=1
```

SC-004 (1 ГиБ ≤30 с), миллион строк в готовом GUI, три набора, точные переходы и
production export UI здесь не объявляются пройденными. SC-001 — NOT_RUN по
согласованному отсутствию участников; см. `usability.md`.
