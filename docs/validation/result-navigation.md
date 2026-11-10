# T073: точный переход и устаревшая версия

Enter и двойной щелчок по строке выбирают конкретное совпадение. Поле
«Совпадение» принимает номер с 1 в uint64, включая диапазоны за пределами
сокращённого preview. Go читает одну metadata строку и одну fixed-width запись
диапазона; массив всех совпадений не создаётся.

Перед переходом проверяются generation набора, опубликованная граница, версия
ledger/строки/range, root/revision буфера и границы pieces/code points. Для диска
проверяется SourceVersion до открытия и ещё раз после mapping. Dirty буфер не
подменяет дисковую версию. Отсутствующая вкладка открывается с исходным codec/BOM;
разные исходные номера root переводятся в текущие глобальные координаты.

При stale cursor не меняется: прежний payload остаётся в панели, актуальность
помечается отдельно от полноты. Диалог предлагает повтор в новый ID либо отмену.
Правки/закрытие буфера сразу делают относящиеся к нему наборы Stale. На переходе
снимается ограничение FilterID; native явно раскрывает строки совпадения, в том
числе скрытые Scintilla. Документ, undo, disk source и прежний набор не меняются.
Наблюдаемая SourceVersion не объявляется CAS против внешнего writer после проверки.

Проверки на текущем Linux-хосте:

- `build/reports/result-navigation-core.log`: PASS; реальный mixed UTF-8/UTF-16
  root/provenance, повреждённые границы, новая revision, закрытый документ,
  сохранение cursor при отказе.
- `build/reports/result-navigation-desktop-final.log`: PASS; обычный Find/Replace,
  поиск без открытых вкладок и открытие UTF-16 BE/BOM/CRLF из результата;
  Enter/двойной щелчок выбирают разные совпадения строки, stale dirty buffer и
  изменённый диск не используют старый offset, отмена/повтор сохраняют старые
  наборы. Шесть Qt наборов содержат 12 строк; новый запрос берёт свежие версии.
- `build/reports/result-navigation-race.log`: PASS сквозных переходов/повторов
  с детектором гонок Go. Этот прогон предшествовал дополнению флага native reveal;
  флаг отдельно проверен последующим Qt и sanitizer прогоном.
- `build/reports/result-navigation-native.log`: PASS, Qt Results (6 checks),
  включая точную передачу номера совпадения >2^53.
- `build/reports/result-reveal-native.log`: PASS, Qt Projection (9 checks),
  включая скрытую строку, сохранение document pointer/text/undo и отказ flags.
- `result-navigation-asan.log`, `result-reveal-asan.log`: PASS ASan/LeakSanitizer.
  LeakSanitizer запущен вне ptrace sandbox; тестовые данные синтетические.
- `result-navigation-ubsan.log`, `result-reveal-ubsan.log`: PASS UBSan.
- `result-navigation-go-all.log`, `result-navigation-vet.log`,
  `result-navigation-staticcheck.log`: Go test/vet/Staticcheck PASS.

Qt прогоны offscreen не подтверждают физический ввод/IME другой ОС.
100 переходов и общая производительность остаются приёмочной T076.
