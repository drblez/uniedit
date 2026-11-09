# T059: подсветка редактора

На текущем Linux-хосте проверен путь неизменяемый root → Bulk worker/Lexilla →
проверенные style/fold/line-offset artifacts → семантические роли Go → Qt container styling.
Полный baseline имеет ключ root/revision; смена Full/Windowed его не пересоздаёт.
Порции применения ограничены; Qt не запускает лексер и не создаёт undo от цвета.

Фактические результаты в `build/reports`:

- `phase3-styling.log`: JSON/XML, правильные роли, неизменные revision/источник,
  повторное использование baseline, повреждение кэша, дальнейший ввод, очистка после остановки — PASS.
- `phase3-shared-baseline.log`: JSONL 3,6 МБ, Full→Windowed→Full, те же файлы
  baseline и семантические роли, race — PASS.
- `phase3-cache-lifecycle.log`: Bulk удаляет только собственный закрытый cache,
  не root/WAL; общий directory barrier остаётся State-only — PASS.
- `phase3-styling-race.log`, `phase3-styling-vet.log`,
  `phase3-styling-staticcheck.log` — PASS.
- Native `editor_styling`: 4/4, `main_window`: 4/4 — PASS.

Отказ цвета сохраняется в метаданных вкладки с причиной (память, срок, I/O,
недоступный worker или повреждение). Автоматический повтор отключён; меню позволяет
явный повтор. При неизвестном Close участники и root pin удерживаются до подтверждённого Wait.

Qt использовал offscreen/Fusion и compose input context. Это проверка native Qt,
а не приёмка GPU, системного IME или нативных Windows/macOS.
