# Полное копирование Browse

2026-11-09, текущий Linux-хост. T084: PASS.

`internal/view/copy.go` читает глобальный DocRange полными UTF-8 chunks ≤64 КиБ.
Размер измеряется потоком; admission учитывает полный UTF-16/native peak, без
фиксированного ограничения 16 МиБ. Перед каждым проходом SourceRoot и после него
проверяется metadata закреплённого descriptor. Clipboard публикуется только
после полного draft; при отказе draft отменяется, прежний clipboard сохраняется.

`TestBrowseCopyBeyond16MiBAndStreamingFallback` использует настоящий Browse/Qt,
production workers и локальную Btrfs:

- clipboard 18 874 368 bytes: PASS, 3.72 с, сравнение всего содержимого;
- тот же диапазон, peak budget 16 МиБ: предложен отдельный экспорт, PASS, 4.79 с;
  размер и SHA-256 опубликованного файла равны независимому потоковому oracle;
- исходный файл после обеих ветвей имеет прежний SHA-256;
- частный UTF-8 экспорт использует общий безопасный save protocol, исходный
  dirty/save revision не меняется; успешный экспорт не разрешает Cut удалить текст.

Race-тесты проверяют полный диапазон >17 МиБ, все семь кодировок/BOM/EOL,
целые границы chunks, Cancel до I/O. Отчёты `browse-copy.log`,
`browse-copy-app.log`, `browse-integration-qt.log` находятся в `build/reports`.
