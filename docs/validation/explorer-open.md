# Открытие из Проводника Windows и режим «только для чтения»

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
режимы чтения и просмотра, защищённую DACL текущего SID, запрет remote clients и проверка
owner pipe. FILE_FLAG_FIRST_PIPE_INSTANCE исключает второй listener. Одна
serve goroutine/pipe, unbuffered канал, один pending batch desktop. Overlapped
I/O отменяется и физически завершается до освобождения OVERLAPPED/буфера/handle.
Нет shell-команд, сетевого транспорта, сторонней зависимости или изменения сеанса.
После неизвестного ACK запрос не повторяется и второй сеанс не создаётся.

Wine: 6 launch тестов PASS; source ReadOnly attribute PASS. Два NTFS ACL теста
явно SKIP в Wine и обязательны для нативного Windows CI. Логи:
`build/windows/launch-tests.log`, `source-permissions-tests.log`.

Qt: ExternalLaunch (несохранённые правки, идентичность, ошибки файла и параметры запуска) и FilesystemReadOnly
(без --read-only, запрет ввода IME и записи при доступном копировании) добавлены в проверку интерфейса на Windows.
Проверка установленного приложения запускает поставочный `.exe` через ShellExecuteExW из System32,
с Unicode/пробелами и отдельным тестовым LOCALAPPDATA. Проверяет cold/warm,
ввод в режиме только для чтения, повторное открытие вкладки с несохранёнными правками, явное сохранение, штатный Exit и новый cold start.
Итоговые результаты приведены ниже.

Пользовательская Windows 11 и нативный запуск на macOS не проверены этим изменением.


## Быстрая проверка на NTFS

[Windows source permissions, run 43393521845](https://github.com/drblez/uniedit/actions/runs/43393521845/job/131778914376)
— **SUCCESS**. Все три `TestWindowsSource*` прошли: ReadOnly attribute, readable
DACL без записи и читаемый файл под каталогом без FILE_LIST_DIRECTORY.

Первоначальная подготовка контрольного файла без права просмотра каталога была неверной: SetNamedSecurityInfo
распространял ACL родителя на наследующий файл и лишал файл права чтения. Новая
проверка `os.ReadFile` подтвердила проблему fixture. Теперь файл получает explicit
protected DACL до изменения родителя; родителю разрешены traverse/metadata/sync,
но запрещено перечисление. Прямое чтение успешно, перечисление отвергнуто, затем
проверяется OpenLocalSource. Защита production-кода и ожидаемые права не ослаблены.


## Итоговая проверка на Linux

Коммит `57c1ae593f97c4f97efcb9b47bafdec67019d9f5`, версия 0.1.0-preview.5.
`build/reports/quality.json`: **PASS**, 17/17 шагов, полная application-build,
`source_changed_during_checks=false`. тесты Go, проверка гонок и `go vet`/Staticcheck, Python (41),
integration, полный Qt (305,685 с), upstream XPath и четыре fuzz harness — PASS.
Native none/address/undefined: каждый — 33 набора, 284 PASS, 0 FAIL, 0 SKIP.
Ранние прогоны с изменениями теста/GoDoc во время проверки не выдавались за полный
PASS: после завершения изменений выполнен этот финальный прогон.

Новые Qt-сценарии ExternalLaunch, FilesystemReadOnly и прежний CLI/drop — PASS
(2,574 с). ExternalLaunch/FilesystemReadOnly в настоящем Wayland/GTK3 — PASS
(2,550 с). GoDoc новых Request полей/API прочитан `go doc` без ошибок.
передача запуска в Windows: 6 PASS в Wine, в том числе под -race; ShellExecuteEx
структура/process-handle проверены в Wine безопасным --version (exit 0).
Установленный редактор проверялся отдельно на Windows.

SHA-256 Linux executable `build/bin/uniedit`:
`c81faa0a45005010daf7b4afe00b53f311f3f33b248a8e161bd87ead21542dc0`.


## Итоговая проверка Windows и установленного редактора

[Run 43396385613](https://github.com/drblez/uniedit/actions/runs/43396385613)
на том же коммите — **SUCCESS**, оба jobs: Windows права доступа к исходному файлу и windows.
`windows-ci.json`: native_windows=true, runtime/go-test/go-race/go-vet/qt-typing
— PASS, failures пусты. В исходных байтах Go и race логах присутствуют PASS всех Windows
launch и трёх source-permission тестов; в Qt — CLI/drop, ExternalLaunch,
FilesystemReadOnly. Шесть профилей исходного окружения, настройки Qt (47) и меню Lua (4)
также PASS.

В `installer.json` для версии `0.1.0-preview.5` и коммита
`57c1ae593f97c4f97efcb9b47bafdec67019d9f5` поля `status`, `install_uninstall`,
`installed_input` и `installed_open` имеют значение `PASS`. Для публикации
выпуска проверка `installed_open` обязательна.

`installed-open/open.json`, delivery `ShellExecuteExW/Open with` — PASS:

- Холодный запуск из System32, Unicode и пробелы в пути — PASS.
- Повторный запуск передаёт файл существующему процессу — PASS.
- ReadOnly файл не изменяется через настоящий VK_PACKET ввод — PASS.
- Повторно открытая identity сохраняет признак несохранённых правок текст; без сохранения файл не меняется — PASS.
- Явное сохранение, штатный Exit, новый запуск нового процесса и Exit — PASS.

Установленный exe также прошёл прежние 200 символов SendInput/VK_PACKET/RU,
clipboard/Backspace/Undo/Save/Exit. Физическая клавиатура и OS IME — NOT_RUN.
Локальные отчёты: `build/preview5-windows-reports`; raw логи сохранены внутри
`diagnostics.zip`. Все T207–T211 выполнены; формат сеанса не менялся.

Установщик: `UniEdit-0.1.0-preview.5-windows-amd64-setup.exe`, 22738385 байт.
SHA-256 сверён с CI installer.json и checksum-файлом:
`da36a60cf180cbf51a9d580250a080c9a9095b6da8fb2af11c35b8e61b2690ae`.


## Опубликованный выпуск

Тег `v0.1.0-preview.5` указывает на проверенный commit
`57c1ae593f97c4f97efcb9b47bafdec67019d9f5` и отправлен в origin и github.
[Release workflow 43399270504](https://github.com/drblez/uniedit/actions/runs/43399270504)
— **SUCCESS**. [Выпуск preview.5](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.5)
опубликован как предварительный выпуск, содержит установщик и checksum.
GitHub контрольная сумма на сервере installer совпал с локальным и CI SHA-256 выше.
Опубликован проверенный CI artifact; перед выкладкой повторной сборки не было.
