# Навигация и фрагменты больших строк

2026-11-09, текущий Linux-хост. T080/T081: PASS.

- `go test -race ./internal/app ./internal/view`: PASS. Семь кодировок,
  смешанные base/add pieces, CRLF/CR/LF, исходные строки и EOF, Unicode границы,
  сохранение документа/history, uint64 шкала до MaxInt64.
- `browse_navigation_test` Qt Test: 4/4 PASS. Нормализованная полоса хранит
  точные metadata >2^54 отдельно от int Qt; coalescing, BUSY retry, смена вкладки,
  Shift/Ctrl/Home/End и readonly текст.
- `TestGlobalNavigationAcrossWindows`, реальный Qt + четыре production workers:
  PASS, 1.85 с. Windowed файл 2 100 000 bytes, GoToLine 100001→raw 300000,
  Ctrl+A, три положения глобальной полосы (середина/EOF/начало), полный Copy,
  неизменность исходных bytes и revision.
- `TestHorizontalLongLineReadsOnlyTargetWindow`: PASS с race, виртуальная одна
  строка 100 МиБ и 1 ТиБ. I/O ≤64 КиБ, объём чтения/страницы ограничен экранным
  бюджетом; окно содержит позицию за пределами исходного экрана. При множестве
  коротких строк левый контекст сокращается, пока target не попадает в страницу.
  Нет прохода до начала длинной строки и полного индекса как условия показа.
- Windowed использует `ReadRootAround`, SourceRoot — `ReadSourceAround`.
  Диапазон поиска по-прежнему определяется root/source, а не экранной страницей.
  Короткие чтения используют выделенный Viewport worker; Bulk поиск не занимает
  его очередь (разделение ролей проверяется worker integration suites).

Отчёты: `build/reports/browse-navigation-go.log`, `browse-navigation-qt.log`,
`browse_navigation_test-none.txt`, `browse-horizontal.log`. Qt — offscreen;
нативный ввод рабочего стола и большие реальные fixtures проверяются отдельно.
