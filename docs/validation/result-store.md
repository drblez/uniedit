# Дисковые результаты и checkpoint — T063, T067–T069

Проверено 2026-11-09 на текущем Linux x86_64 хосте, Go 1.27.3,
локальная Btrfs; конституция 3.1.0. UI-панель, полный search job и приёмка
US-02 остаются следующими задачами. Поставочный адаптер возобновляемого экспорта
и предложения продолжения/отказа подключаются в T074; здесь проверяется его ядро
через contract adapter с реальными файлами.

## Набор результатов

Миллион metadata строк записан и полностью прочитан, включая immutable payload.
Дальние row IDs 555555 и 999999 прочитаны точно. Финальный прогон:

| Показатель | Значение |
|---|---:|
| Строк / совпадений | 1 000 000 / 1 000 000 |
| Кэш с запасом на map capacity | 8 336 385 bytes |
| Живая Go heap до / после GC | 540 360 / 8 498 240 bytes |
| Metadata на диске | 587 888 960 bytes |
| Запись + полный проверочный проход | 93,09 с |

Этот контрактный прогон отдельно делает Sync каждой порции и читает каждый
payload; он не является измерением полного поиска SC-004 ≤30 с. В раннем
прогоне найден лишний буфер 64 КиБ на чтение короткого blob; размер чтения
уменьшен до фактического frame, мелкие записи объединены в порции до 256 КиБ.

Проверены CRC payload/metadata, чужое поколение, оборванный последний Commit,
ENOSPC и short write, ошибки Sync payload/metadata/index. Boundary после отказа
не продвигается, повторная запись блокируется, прежние строки читаются.
Несовпадающая revision диапазонов отклоняется до I/O; исходный номер
math.MaxUint64 сериализуется без потери точности. Изменение исходного файла
не изменяет сохранённый текст; Stale не подменяет Completed/Incomplete.

## Возобновляемый вывод

Contract adapter на Linux использует реальные identities dev/inode,
Sync/atomic rename manifest и no-clobber link назначения. 189 сценариев/подсценариев
проверяют полный и выбранный набор с пропуском средней строки, Unicode строку
1,2 МБ, все границы Write/Sync/manifest/Close/publication, повтор Resume дважды.
Продолженный файл побайтно равен независимо собранному непрерывному выводу,
включая номера/порядок и пометку неполноты. Полезные bytes checkpoint находятся
на границе UTF-8 символа, в том числе внутри длинной строки.

Подмена/укорочение/изменение temp, изменение selection/generation, неизвестный
I/O owner и отмена проверки префикса не допускают дописывания/truncate.
Cancel удерживает pin и предыдущую точку; явный Discard освобождает только свои
данные. Возникшее чужое назначение остаётся неизменным. Повтор публикации
возможен только после обследования её отсутствия и полного собственного temp;
установленная публикация обследуется и завершается без повторного link.

## Контрольная точка поиска

USC1 codec и VerifyResume проверены на round-trip, hash/повреждение,
границу полного символа/строки, stale root, изменение обработанного префикса,
прогресс и Cancel. Возвращённое SHA-256 состояние продолжено и сверено
с независимым хешем prefix+tail. ID повторного запуска и повышенный regexp
бюджет не изменяют семантический QueryHash; образец/версии/формат изменяют.

## Повторение

```sh
. build/env.sh
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" \
go test -tags integration ./integration -run '^TestMillionResultRows' -count=1 -v
go test -tags integration ./integration -run '^TestResult|^TestExport' -count=1 -v
go test -race ./internal/search ./internal/worker ./internal/result
UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker" \
go test -race -tags integration ./integration -run '^TestResult|^TestExport|^TestRegexp' -count=1
```

Отчёты: `result-store.log`, `result-store-million-final.log`,
`result-export-resume.log`, `result-store-export.log`, `search-checkpoint.log`,
`result-search-race.log`, `result-search-integration-race.log`,
`result-search-vet.log`, `result-search-staticcheck.log`, `result-godoc.txt`.
Windows/macOS в этих контрактных прогонах не запускались. Файлы новой схемы
не изменяют пользовательские документы; неизвестное поколение не перезаписывается.
