# Подсветка SourceRoot

2026-11-09, текущий Linux-хост. T085: PASS.

Browse использует тот же production Bulk Lexilla, semantic roles, палитру,
проверку SHA manifest и удаляемые cache artifacts, что Full/Windowed. SourceRoot
закрепляется SourceVersion + strict Format; reuse дополнительно сверяет кодировку.
Идентичность/metadata проверяются до и после полного потокового UTF-8 преобразования.
Qt получает только byte роли bounded текущего окна и не читает файл/не запускает lex.

Перед подготовкой полного цвета governor оценивает полный codec/native peak.
Недостаток RAM/места, slow/error worker выключают цвет с устойчивой причиной;
текст, навигация, поиск и история работают независимо. Повтор требует явного
«Обновить подсветку»; новое окно не снимает установленный запрет и причину.

`TestBrowseSharedStylesAndMemoryFallback`: PASS, обе ветви, 1.50 с.
Малый JSON получил Number role от реальной Lexilla в настоящем BigFileView.
JSON 1.4 МБ при peak budget 16 МиБ выключил цвет с видимым статусом; глобальная
прокрутка и выделение работают, bytes не меняются, повторного запуска lex нет.
`go test -race` для app/view/source/document/highlight: PASS.

Отчёты `build/reports/browse-integration-qt.log`, `browse-styling-go.log`.
Полная матрица задержек/ошибок/pressure трёх режимов выполняется в T086.
