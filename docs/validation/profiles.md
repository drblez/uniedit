# Профили и производные результаты

Профиль schema 1 хранит name, panels (commands/lines/results/dock), shortcuts и
conflict_policy=reject. Classic и ISPF Enhanced отличаются видимостью командных
полей; доступность команд, форматы, документ, Undo, фильтры и наборы не меняются.
Настройки отдельно от recovery: State ManifestObject ID 2, Generation 1, UPR1
append frames, CRC, Write/Sync. Повреждённый/неизвестный хвост сохраняется и
запрещает новые записи настроек до обследования. Последняя проверенная настройка
остаётся доступной; документы открываются независимо от настроек.

До записи проверяются schema и effective shortcuts, включая не редактируемые
QAction и platform defaults. Дубли и системные Alt+F4/Ctrl+Alt+Delete/Meta keys
отклоняются целиком. Диалог позволяет отключить сочетание явным очищением поля,
пустые первоначальные поля используют штатные клавиши платформы.

Домен: profile journal restore/CRC/tail, conflict rejection PASS; native profiles
3/3 PASS. `build/reports/profiles.json`: PASS, actual Qt 6.88 с, в том числе профиль с
dirty/filter, конфликт до apply, Restart→Restored и Enhanced без ручного toggle.
Проверены исходный набор 2 строки/2 совпадения, независимый derived 1/1 после
перезаписи исходного файла, переход по прежнему диапазону и отказ stale соседей.
Смешанный X+I/Undo/Redo прошёл общую регрессию. Прогон offscreen не подтверждает
физические клавиши/IME. Доменный race для Profile/Derived также выполнен.

DerivedView читает readonly frozen ResultStore и его полные UTF-8 payload,
включая текст за 512-byte preview. Исходные source IDs, строки, ranges, версии и
Completeness сохраняются; source Open/Scanner/DirectoryWalker не вызываются.
KMP prefix допускается до выделения, работа отменяется. Новый набор материализует
выбранные данные в независимое дисковое поколение: закрытие родителя не ломает
копирование/экспорт потомка. Цена — место и копирование cache, без повторного поиска.

Соседи — отдельные bounded previews 2+2 строк той же версии. Закрытый/изменённый
источник даёт явный статус недоступности, старый текст результатов сохраняется.
Чтение соседей никогда не меняет сами результаты или документ.
