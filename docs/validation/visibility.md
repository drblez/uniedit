# Карта видимости и цепочка фильтров

2026-11-09. T087/T089/T090: PASS базовых контрактов. GUI/полный filter job
проверяются последующими задачами; готовность всего US-06 этим отчётом не заявляется.

- Сначала compiled RED с явными неподдержанными операциями; после реализации
  property-набор сравнивает All/None/Bitmap, rank/select и Contains с независимым
  boolean oracle на границах 65535/65536/65537 и произвольных масках.
- Worst-case alternating 4 000 000 000 строк: 2 000 000 000 visible, uint64
  rank/select за 2^31, логически записано 500 000 000 bitmap bytes. Виртуальный
  data backend проверяет реальные chunks и не размещает полгигабайта в RAM.
  Directory хранится отдельно; пользовательский текст не копируется в маску.
- Более 16 МиБ разных bitmap pages пропущено через LRU: resident кэш ≤8 МиБ.
  Публичный Page возвращает owned копию; изменение Bits не отравляет verified cache.
- CRC bitmap/metadata, schema/header, stale root/revision, неполный source/draft,
  Cancel до I/O, отказ Sync и запрет повторного использования failed writer: PASS.
- ONLY хранит AND условий на полной исходной строке. CONTEXT принимает uint64
  без предела 10000; saturating границы проверены у MaxUint64. Исключения хранятся
  отдельно и применяются после контекста. RESET очищает всё одним действием.
- Метаданные методов копируются, прежняя цепочка не меняется. State/output
  generation отделены от semantics/checkpoint hash и исходной root/revision.

`go test -race ./internal/view -count=1`: PASS, 44,936 с. Отчёты:
`build/reports/visibility-red.log`, `filter-chain.log`, `visibility.log`,
`visibility-race.log`. Успех unit/contract не подменяет реальную GUI приёмку T095.

## Потоковое построение и повтор (T091)

`FilterJob` читает полный закреплённый root через общий strict scanner поиска.
Рабочая маска — одна страница (8 КиБ); завершённые страницы записываются на диск.
Контекст вычисляется двумя проходами внутри страницы и rank/select соседних
опорных строк: размер N не увеличивает RAM и не ограничивает исходный документ.
EXCLUDE объединяет прежние исключения только с совпадениями frozen visible mask.

Checkpoint UFL1 содержит SHA-256 семантики и области EXCLUDE, raw-prefix proof,
decoder и координаты, подтверждённые Sync data→directory и незаполненную маску.
Публикация Ready происходит после EOF и проверки версии. Restore принимает лишь
точные физические границы draft: неподтверждённый хвост требует инспекции, он не
обрезается автоматически. Ошибка Save не объявляет checkpoint подтверждённым.

Проверка на текущем Linux-хосте: `go test -race ./internal/view -run
'^(TestFilterJob|TestFilterContext|TestFilterExclusion)' -count=1` — PASS,
`build/reports/filter-job-race.log`. Проверены семь кодировок, CR/LF/CRLF,
пустой документ/логический EOF, повтор после 65 536 строк, изменение raw prefix,
отмена, нехватка места, сбои Sync/Save, повреждение checkpoint, контекст на стыке
страниц и N=MaxUint64. Это проверка движка; GUI-приёмка T095 ещё не выполнена.
