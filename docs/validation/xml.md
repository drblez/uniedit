# XML — приёмка на текущем хосте

T109–T115 завершены. `build/reports/xml.json` — PASS: actual Qt сценарий
46,68 с, пик RSS дерева 164 331 520 байт (156,72 МиБ). Он включает XML,
регрессию JSON, baseline styles и девять отказов цвета Full/Windowed/Browse.
Offscreen/compose не подтверждает аппаратный ввод и IME.

Проверка использует кодировку/xml RawToken и явный namespace стек: prefix,
local name и URI раздельны, default namespace не применяется к unprefixed attrs,
expanded имена атрибутов уникальны, начало/конец совпадают по lexical QName.
Необъявленные prefix, неправильные reserved bindings и QName отклоняются.
Правила сверены с [Namespaces in XML 1.0](https://www.w3.org/TR/xml-names/)
и [XML 1.0](https://www.w3.org/TR/xml/). DTD/directives/XXE запрещены; decoder
не получает Entity map или resolver внешних ресурсов. Диагностика не возвращает
произвольный текст encoding/xml, только фиксированный reason и исходную позицию.

Форматирование копирует CharData, CDATA, комментарии, PI, префиксы и quoted
values побайтно в черновик в UTF-8; нормализует separators атрибутов и whitespace
вне корня. Внутри корня новые межэлементные отступы не добавляются. Mixed content,
xml:space=preserve и неизвестное xml:space дают объяснённый отказ без Commit.
Даже после записанного префикса отказ сохраняет root/dirty/history.

Полный результат готовится в дисковом add store, затем фиксируется одной общей
Go undo-группой. Проверены все семь кодировок на domain уровне, actual Full UTF-16BE
с XML declaration и Windowed UTF-8 с 220 000 элементами. До сохранения файл неизменён;
сохранение всего документа совпал с независимым byte oracle, Отмена и сохранение восстановили оригинал.
ReadOnly допускает validate/query/fold и отклоняет format.

Decoded поиск различает текст и атрибуты, сопоставляет сущности; KMP проходит
соседние CharData/CDATA без объединённой строки. Выделяется исходный диапазон
логического text node/значения той же revision. Результаты за фильтром раскрываются.
Fold скрывает исходные внутренние строки элемента общей visibility mask;
при редактировании и просмотре это не изменение корня и истории, RESET восстанавливает полный вид.

До роста RawToken буферов допускается консервативный peak, нет fixed product
лимита входа/токена/результата. Admission arena удерживает настоящий aggregate
high water до конца job; последовательные малые узлы не делают OS/RPC sample
каждый раз. Прогресс и Cancel доступны внутри большого токена. После отмены
не начинается новые метаданные I/O/навигация с отменённым контекстом.
`xml-cancel-repeat.log`: 10/10 PASS с нормальным State/registry drain.

`xml-domain-race.log` — PASS. `xml-fuzz.log`: 36 051 исполнение, 11 с, PASS.
`xml_styles_test-none.txt`: 4/4 PASS; многолинейный CDATA/comment/PI контекст,
styles/fold/lineState на страницах 7/17/65536 совпадают с полным lexer,
Cancel/ошибка derived storage не публикуют Ready. Actual отключение подсветки при отказе
проверен во всех трёх режимах и не блокирует текст/поиск/правки/историю.

Воспроизведение после `. build/env.sh`:

```sh
python3 scripts/scenarios/xml.py --build build
python3 scripts/test-native.py --build build --headless --suite xml_styles
```

Bridge 1.15: actions 45–49, admitted literal query modes 7/8. Повторное использование
QAction ID в меню сохраняет единые capabilities/shortcut. CLI сценариев исключают
свой каталог из начала sys.path, поэтому json.py не подменяет stdlib json.
Вся P1-функциональность историй реализована; общие проверки и приёмка фазы 13
ещё выполняются. SC-001 остаётся NOT_RUN по согласованному отсутствию участников.
