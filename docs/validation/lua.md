# Lua, JSON/XML-команды и Base64

Изменение по запросу владельца от 2026-11-13, версия 0.1.0-preview.4.
Спецификация FR-067–FR-071, задачи T197–T206.

## Реализация

- Lua 5.5 через закреплённый Golua v0.4.0; библиотека включается в Go executable,
  отдельная установка интерпретатора/демона не нужна.
- `internal/scripting/builtin/json.lua` и `xml.lua` определяют прежние команды
  JSON/JSONL/XML, tree и XPath. Старые Go menu dispatchers удалены, ID и подписи
  сохранены. Парсеры, formatters, XPath, XXE-защита и работа с корнем остаются API ядра.
- Base64/URL-safe алгоритм написан на Lua. Строки до 3 КиБ обрабатываются раздельно
  с общим immutable bytecode и отдельными VM; переносится только хвост/padding.
  Decode принимает канонические хвосты без '=' и проверяет остаточные биты.
- Явный запуск внешнего `.lua` использует отдельную ISPF-панель и controlled
  чтение в рабочем процессе с проверкой метаданных. Lua read/write заменяют выделение, без него —
  весь root. Запись готовит один PreparedEdit, Commit только после успешного Lua.
- Нет запуска скриптов при открытии/старте/restore. Не подключены OS/network/file
  библиотеки, нативные модули и неуправляемые сопрограммы. Выделения интерпретатора ограничиваются
  governor, CPU/time/memory ограничиваются. Ошибка сообщает номер строки без
  исходного пользовательского error()-текста в журнале.
- Руководство `docs/scripting/lua.md`, примеры `examples/lua`, лицензия и описание
  локальных расширений попадают в поставку рядом с приложением.

## Предварительные проверки

- Unit: реальные yield/resume, syntax/runtime error, невозможность обойти memory
  через host strings, infinite loop, Cancel, медленный ввод-вывод в приложении, sandbox/noquotas,
  маршрутизация всех прежних structured ID — PASS.
- Lua Base64 против stdlib oracle/RFC 4648: пустой ввод, ASCII, русский, NUL,
  invalid UTF-8 байт, CR/LF/CRLF, standard/URL-safe, канонические неполные группы,
  invalid padding/алфавит/хвост, все границы 1..9 байт и writer failure — PASS.
- Editor: Full range/selection, UTF-8/UTF-16LE/UTF-16BE/CP1251, одна группа отмена и повтор,
  ошибка после частичного write, отмена, ReadOnly, ошибка кодировки и запланированная
  структура после ошибки Lua — PASS; без автоматического сохранения и частичной фиксации корня.
- Последний целевая проверка гонок: scripting 12,925 с, app 3,093 с — PASS. Включены
  параллельные независимые VM с общим immutable bytecode.
- Qt headless: три Lua сценария — PASS (11,201 с): selection/whole, отмена и повтор,
  внешний UTF-8 BOM script через настоящую панель, Windowed whole root.
- Wayland/GTK3 на текущем Linux-хосте: Lua/Base64, JSON полный и частичный буферы,
  XML Full UTF-16/Windowed UTF-8 и XPath — PASS (27,945 с).
- Native Lua menu/picker: 4 PASS в headless и Wayland, включая Enter, неверный
  extension, F12 и контекстную справку. Python — 41 PASS.
- `go test ./...`, vet и Staticcheck — PASS; upstream runtime/stringlib — PASS.
- Probe поставки: Lua license, patch notes, guide и examples — PASS.

## Исправления интеграции Lua

Первоначальный CallContext вокруг каждого resume вызывал panic учёта памяти:
frames создавались до yield, а освобождались уже в другом контексте. Теперь весь
запуск имеет один memory context, а host-only ResetTimeSlice начинает новый
вычислительный участок без сброса memory/compliance.

Race выявил ReleaseBytes после terminal reply у coroutine; освобождение перенесено
до reply, чтобы caller мог безопасно закрыть VM. Boundary test обнаружил gsub,
который возвращал исходную строку после удаления всех её символов; исправлено
условие пустого builder. Все изменения и исходные hashes перечислены в
`third_party/golua/UNIEDIT-PATCH.md`; исходники остальных файлов не менялись.

## Итоговая проверка на Linux

Полная сборка версии `0.1.0-preview.4` прошла на коммите
`c80ab790b882f3ec4d9f87c4ccd6ee33c863d6a1`. Повторная проверка использовала эту
сборку с `--skip-build`. Между сборкой и повтором изменилось только ожидание
состава меню в тесте.
`build/reports/quality.json`: **PASS**, все 16 шагов, исходники во время проверок
не менялись. тесты Go, проверка гонок, `go vet` и Staticcheck, Python (41), integration, полный Qt,
upstream XPath и четыре fuzz harness — PASS. Полный Qt: 394,231 с.
Native none/address/undefined: каждый из трёх прогонов — **33 набора, 284 PASS,
0 FAIL, 0 SKIP**. Wayland-проверки перечислены выше.

SHA-256 `build/bin/uniedit`:
`0a92d40d67f5fc122e9e1a7188095a2b1a6d387c6306b519bd7be90bfd77e846`.

## Windows CI и установщик

[Run 43360483769](https://github.com/drblez/uniedit/actions/runs/43360483769)
на том же коммите — **SUCCESS**. `windows-ci.json`: runtime, go-test, go-race,
go-vet и qt-typing — PASS. В Qt JSON-логе фактически присутствуют три
`TestLuaNative*` с PASS, JSON полный и частичный буферы и XML/tree/XPath-сценарии.
Отдельные проверки: тесты меню Lua и выбора файла на C++ — 4 PASS; проверка настроек — 47 PASS;
шесть профилей исходного окружения Windows11/Fusion × 100/125/150% — PASS.

`installer.json`: version 0.1.0-preview.4, status/install_uninstall/installed_input —
PASS, commit `c80ab790b882f3ec4d9f87c4ccd6ee33c863d6a1`. Проверены установленный
среда выполнения, 100 Unicode и 100 русских символов через SendInput, буфер обмена,
Backspace, отмену, сохранение и выход. Физическая клавиатура и OS IME — NOT_RUN.

Скачанный из этого CI installer: `UniEdit-0.1.0-preview.4-windows-amd64-setup.exe`,
22 711 248 байт; SHA-256 совпадает с installer.json и checksum-файлом:
`03b93594d3fd8ea34b01fbf73379307e16e8ac6e3bf36c1c6ee35e931652f83f`.

## Выпуск

Тег `v0.1.0-preview.4` указывает на проверенный выше code commit и отправлен
в origin и github. [Release workflow 43362787812](https://github.com/drblez/uniedit/actions/runs/43362787812)
— **SUCCESS**. [Предварительный выпуск](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.4)
содержит установщик и файл `.sha256`. SHA-256 установщика на GitHub совпал с
локальной контрольной суммой и отчётом CI. Опубликован установщик из успешной
сборки точного коммита тега.

Физическая Windows 11 владельца и нативный запуск на macOS не проверены этим изменением.
