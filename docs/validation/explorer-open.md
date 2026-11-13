# Открытие из Windows Explorer и ReadOnly

Запрос владельца от 2026-11-13, FR-001/FR-003, T207–T211.

## Подтверждённые дефекты

- Повторный запуск не передавал аргументы работающему экземпляру, хотя registry
  имел эксклюзивный LockSession. Второй процесс не мог инициализировать тот же
  профиль. Добавлена передача Windows named pipe до открытия registry/UI.
- Source traversal требовал FILE_GENERIC_READ у родителей, включая
  FILE_LIST_DIRECTORY и READ_CONTROL. Для чтения известного файла эти права
  избыточны; теперь требуются FILE_READ_ATTRIBUTES|SYNCHRONIZE. Строгий private
  State, no-reparse и проверка типа/identity исходника сохраняются.
- Автоматический ReadOnly из writable-пробы уже присутствовал в OpenTicket и
  PrepareEditor. Добавлены независимые проверки атрибута, DACL и реального ввода.

## Реализация и приёмка

`internal/launch`: схема UEL1, до 256 КиБ, абсолютные локальные Unicode-пути,
ReadOnly/Browse, protected DACL текущего SID, запрет remote clients и проверка
owner pipe. FILE_FLAG_FIRST_PIPE_INSTANCE исключает второй listener. Одна
serve goroutine/pipe, unbuffered канал, один pending batch desktop. Overlapped
I/O отменяется и физически завершается до освобождения OVERLAPPED/буфера/handle.
Нет shell-команд, сетевого транспорта, сторонней зависимости или изменения сеанса.
После неизвестного ACK запрос не повторяется и второй сеанс не создаётся.

Wine: 6 launch тестов PASS; source ReadOnly attribute PASS. Два NTFS ACL теста
явно SKIP в Wine и обязательны для нативного Windows CI. Логи:
`build/windows/launch-tests.log`, `source-permissions-tests.log`.

Qt: ExternalLaunch (dirty/identity/ошибка файла/флаги) и FilesystemReadOnly
(без --read-only, запрет IME/Save, копирование) добавлены в Windows GUI gate.
Installer gate запускает поставочный exe через ShellExecuteExW из System32,
с Unicode/пробелами и отдельным тестовым LOCALAPPDATA. Проверяет cold/warm,
readonly-ввод, dirty duplicate, явное Save, штатный Exit и новый cold start.
Результаты итоговых проверок будут записаны после выполнения.

Пользовательская Windows 11 и нативная macOS не проверены этим изменением.
