# Lua, JSON/XML-команды и Base64

Изменение по запросу владельца от 2026-11-13, версия 0.1.0-preview.4.
Спецификация FR-067–FR-071, задачи T197–T206.

## Реализация

- Lua 5.5 через закреплённый Golua v0.4.0; библиотека включается в Go executable,
  отдельная установка интерпретатора/демона не нужна.
- `internal/scripting/builtin/json.lua` и `xml.lua` определяют прежние команды
  JSON/JSONL/XML, tree и XPath. Старые Go menu dispatchers удалены, ID и подписи
  сохранены. Парсеры, formatters, XPath, XXE-защита и работа с root остаются API ядра.
- Base64/URL-safe алгоритм написан на Lua. Строки до 3 КиБ обрабатываются раздельно
  с общим immutable bytecode и отдельными VM; переносится только хвост/padding.
  Decode принимает канонические хвосты без '=' и проверяет остаточные биты.
- Явный запуск внешнего `.lua` использует отдельную ISPF-панель и controlled
  worker чтение с metadata fence. Lua read/write заменяют выделение, без него —
  весь root. Запись готовит один PreparedEdit, Commit только после успешного Lua.
- Нет запуска скриптов при открытии/старте/restore. Не подключены OS/network/file
  библиотеки, native modules и неуправляемые coroutine. Выделения VM допускаются
  governor, CPU/time/memory ограничиваются. Ошибка сообщает номер строки без
  исходного пользовательского error()-текста в журнале.
- Руководство `docs/scripting/lua.md`, примеры `examples/lua`, лицензия и описание
  локальных расширений попадают в поставку рядом с приложением.

## Проверки до полного gate

- Unit: реальные yield/resume, syntax/runtime error, невозможность обойти memory
  через host strings, infinite loop, Cancel, медленный host I/O, sandbox/noquotas,
  маршрутизация всех прежних structured ID — PASS.
- Lua Base64 против stdlib oracle/RFC 4648: пустой ввод, ASCII, русский, NUL,
  invalid UTF-8 bytes, CR/LF/CRLF, standard/URL-safe, канонические неполные группы,
  invalid padding/алфавит/хвост, все границы 1..9 байт и writer failure — PASS.
- Editor: Full range/selection, UTF-8/UTF-16LE/UTF-16BE/CP1251, одна группа Undo/Redo,
  ошибка после частичного write, отмена, ReadOnly, ошибка кодировки и запланированная
  структура после ошибки Lua — PASS; без autosave/частичного root commit.
- Последний targeted race: scripting 12,925 с, app 3,093 с — PASS. Включены
  параллельные независимые VM с общим immutable bytecode.
- Qt headless: три Lua сценария — PASS (11,201 с): selection/whole, Undo/Redo,
  внешний UTF-8 BOM script через настоящую панель, Windowed whole root.
- Wayland/GTK3 на текущем Linux-хосте: Lua/Base64, JSON Full/Windowed,
  XML Full UTF-16/Windowed UTF-8 и XPath — PASS (27,945 с).
- Native Lua menu/picker: 4 PASS в headless и Wayland, включая Enter, неверный
  extension, F12 и контекстную справку. Python — 41 PASS.
- `go test ./...`, vet и Staticcheck — PASS; upstream runtime/stringlib — PASS.
- Probe поставки: Lua license, patch notes, guide и examples — PASS.

## Подтверждённые исправления embedding

Первоначальный CallContext вокруг каждого resume вызывал panic учёта памяти:
frames создавались до yield, а освобождались уже в другом контексте. Теперь весь
запуск имеет один memory context, а host-only ResetTimeSlice начинает новый
вычислительный участок без сброса memory/compliance.

Race выявил ReleaseBytes после terminal reply у coroutine; освобождение перенесено
до reply, чтобы caller мог безопасно закрыть VM. Boundary test обнаружил gsub,
который возвращал исходную строку после удаления всех её символов; исправлено
условие пустого builder. Все изменения и исходные hashes перечислены в
`third_party/golua/UNIEDIT-PATCH.md`; исходники остальных файлов не менялись.

Общий quality gate и Windows CI ещё выполняются/будут записаны ниже.
Физическая Windows 11 владельца и нативная macOS не проверены этим изменением.
