# JSON и JSON Lines — приёмка на текущем хосте

T102–T108 завершены. `build/reports/json.json` — PASS. Реальные Qt действия,
проверка baseline styles и девять отказов цвета Full/Windowed/Browse выполнялись
одним сценарием за 34,00 с; peak RSS дерева — 164 438 016 bytes (156,82 МиБ).
Аппаратный ввод/IME этим offscreen прогоном не подтверждаются.

Проверены JSON validate/format, поиск отдельно в ключах и значениях, дубли,
исходный порядок и большие числовые лексемы без map/float. JSONL пропускает
пустые строки, форматирует по одной записи на строку; ошибка после двух пустых
строк сообщает исходную строку 3 и точную Unicode позицию. Ошибочный formatter
не публикует уже записанный префикс. Переход переводит UTF-8 offset в raw DocRange
той же revision; скрытые результаты раскрываются.

Полный root форматируется в Full/Windowed одинаковым parser и дисковым add store,
фиксируется одной общей Go undo-группой. Полный Save подтвердил результат,
Undo+Save восстановили исходные bytes; до явного Save файл не менялся.
ReadOnly допускает проверку и отклоняет формат. Resource refusal и отмена чтения
не меняют root/history. Реальный Cancel formatter до Commit сохраняет ревизию,
после него доступны проверка/редактор. Fold объекта/массива скрывает внутренние
исходные строки общей visibility mask, работает в Edit/Browse; это не edit delta.

`json-domain-race.log` — PASS для parser/app/source. `json-fuzz.log`: 65 836
исполнений за 11 с, PASS; грамматика сопоставлялась с encoding/json на valid UTF-8.
`json_styles_test-none.txt`: 4/4 PASS; styles/fold/lineState на швах страниц
7/17/65536 bytes совпадают с полным штатным lexer, включая escape >64 КиБ.
Контекст через окна и отсутствие зависимости текста от готовности цвета
проверяются actual Qt тестами в `json-actual-qt.txt`.

`json-large.log`: результат 269 484 090 bytes (>256 МиБ) действительно записан
на диск, Sync выполнен и файл повторно проверен. Вход генерируется потоком,
целый скаляр не материализуется; peak admission parser — 167 936 bytes,
все leases освобождены. Это измерение working admission, не RSS всего приложения.
Нет фиксированного максимума входа, результата или глубины; растущая ёмкость
стека/KMP проходит admission до выделения и удерживает lease до освобождения.

Команды воспроизведения (после `. build/env.sh`):

```sh
python3 scripts/scenarios/json.py --build build
python3 scripts/test-native.py --build build --headless --suite json_styles
```

Bridge 1.14 добавляет actions 37–44 и query modes 5/6. Форматирование/валидация
не запускают shell, сеть или внешние расширения; исходный текст/запросы не входят
в diagnostics. Новый `COMMAND_CLEAR=60` очищает native history до release Go leases
при завершении сеанса; command bar ASan после этого изменения — 4/4 PASS.
