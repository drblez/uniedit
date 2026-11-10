# Дерево, пути и XPath

Tree — ленивый disk cache: при Build валидируется весь UTF-8 snapshot и записывается
только root. Children возвращает максимум 128 metadata; повторное раскрытие может
повторно прочитать snapshot, но не материализует DOM. Parent/Ordinal/Depth/source
UTF-8 spans сохраняются. Полные имена/URI не теряются за bounded UI preview.

UST1 header закрепляет RootID/Revision/размер/SHA-256 snapshot и CRC; каждый node
имеет CRC frame. Rebind проверяет тот же снимок и полный checksum перед новым
owner. Ошибочный/неизвестный хвост не продолжается. Между действиями все controlled
fd закрываются, Tree.Detach забывает backends и job admission. Повреждённый cache
не объявляется новой версией документа. UTF-8 spans переводятся в настоящие
DocRanges через общий codec-aware root/SourceRoot mapper только после Check.

JSON путь: `$["key"]#n`, где n с единицы различает именно одинаковые ключи,
независимо от типа значения; `[i]` — индекс массива с нуля. Порядок/дубли сохранены.
XML путь: `/Q{percent-encoded-URI}local[n]`, n среди siblings одного expanded name.
Префиксы сохраняются отдельно, путь не зависит от alias. Это формат копируемой
навигации, он не исполняется автоматически как пользовательский XPath.

Qt держит текущий parent и страницу детей; «Раскрыть»/«Родитель»/paging запрашивают
следующий уровень/страницу. Выбор синхронизирует текст, «Курсор → дерево» находит
самый глубокий исходный span. Tree actions, пути и XPath не меняют bytes/dirty/Undo.
Старый Root/revision отклоняется с объяснением, не применяется к новому документу.

XPath: require antchfx/xpath 1.3.9, локальная source поправка expanded-name matching
в third_party/xpath (лицензия/происхождение/точный diff документированы там).
CompileWithNS возвращает ошибку; nil namespace fallback запрещён. Name tests без
prefix означают пустой URI; p:* выбирает весь зарегистрированный URI. Нет MustCompile,
user/external functions, DTD/XXE, XPath 2.x extensions и доступа к файлам/сети из engine.

Закрытый allowlist: node/text/comment; last/position/count, local-name/namespace-uri/name,
string/concat/starts-with/contains/substring-before/substring-after/substring/string-length/
normalize-space/translate, boolean/not/true/false, number/sum/floor/ceiling/round.
Переменные, id(), lang(), processing-instruction(), namespace axis и extensions не
объявляются поддержанными. XML comments сохраняют исходные spans.

XPath исполняется только в Bulk worker. Optional transient navigator graph требует
заранее допущенный RAM peak; это ресурсный отказ, не фиксированный размер XML.
Compile, parse/evaluate и порции до 128 MoveNext имеют ComputeGate watchdog.
Выдача не имеет общего cutoff: bounded records пишутся в отдельный writable CacheObject
между compute permits, затем Sync и Summary подтверждают весь результат. Скаляр
также остаётся полным на диске и копируется полностью при допуске clipboard.
Ошибка/отмена оставляет прежнюю готовую выдачу; неизвестный owner удерживает credit
до подтверждённого Wait. Открытие/правки/ленивое дерево не зависят от допуска XPath.

Доказательства: structure-core-final.log (race), xpath-upstream-tests.log (наш пакет
и upstream module), xpath-integration.log (реальный worker: namespaces, scalar,
10000 узлов, NoMemory и deadline≤5 с), structure_test-none.txt (4/4 native),
structure-actual.log (реальный Qt: JSON дубли, XML namespace, Windowed/Browse 2.5 МБ,
точный clipboard, stale и отказ 32-МиБ XPath без изменения root/исходника).
`build/reports/structure.json`: PASS, actual Qt 15.61 с; Cancel 0.032907 с.
Доменный race PASS, XPath fuzz 5423 выполнений / 11 с PASS. Worker также подтвердил
query >256 КиБ и полный scalar 300000 bytes, без transport cutoff. Native ASan
4/4 PASS; UBSan отражается отдельным отчётом `structure-ubsan.log`.

