# T060: завершение и восстановление

Текущий Linux-хост, настоящие Qt/State workers, Go race detector.
`build/reports/phase3-shutdown.log`: PASS, включая:

- Save/Discard/Cancel закрытия вкладки. Cancel оставляет редактируемый документ;
  Discard не меняет источник; Save публикует полный root.
- Перезапуск восстанавливает dirty root и общий Undo, не перезаписывая изменённый
  внешним процессом источник.
- Шестисекундный Qt modal loop и QInputMethodEvent с Unicode. В итоговом запуске
  durable WAL подтверждён за 2122 мс после ввода, внутри открытого диалога.
- Esc между порциями большой Paste: нет частичного root, последующие ввод/Undo работают.

`phase3-session-race.log`, `phase3-session-vet.log`,
`phase3-session-staticcheck.log`: PASS. Session tests проверяют неизвестные схемы,
локализацию damaged элементов, CRC/обрезанный хвост registry и перенос 2 МиБ opaque
полей, compatible minor/Extra, явную смену пути и добавление/удаление pending Save.

Registry выбирает immutable checkpoint только после WAL Sync, проверки manifest
и directory barrier. OS lock принадлежит State worker. Указатель на Save journal
фиксируется до BeginSave. Незавершённая публикация после restart требует обследования:
повтор Save/закрытие запрещены, участники сохранены; текст/копирование/экспорт доступны.
Никакого выбора по mtime или удаления неоднозначных участников нет.

Drain выполняется вне GUI и не имеет срока: если он ожидает долгую операцию,
пользователь получает запрос прервать её; при отказе drain дожидается завершения.
Неизвестный Close/Wait/IOStalled возвращает ошибку, а не успешное завершение.
Все четыре роли worker останавливаются и подтверждают Wait; удержанные pins
освобождаются лишь после подтверждения. WAL coordinator и его наблюдатель независимы
от диалогов; ошибка Sync блокирует новый Commit, статус виден без ожидания I/O.

Проверка использует offscreen/Fusion/compose; системный IME-демон, GPU и нативные
Windows/macOS этим запуском не проверены.

Дополнительные регрессии после интеграции: `phase3-drain-regression.log`
(три повторения закрытия и остановки во время активной подсветки),
`phase3-final-desktop-race.log`, `phase3-close-preparing.log` — PASS.
Закрытие во время подготовки базы отменяет её между подтверждёнными I/O порциями;
в race-прогоне drain вместе с отменой занял 3,20 с. `phase3-save-continuation.log`
проверяет принудительную паузу после ArmPublication без ложного quarantine
живого Save owner; неизвестный результат выхода по-прежнему требует обследования.
