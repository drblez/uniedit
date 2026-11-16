# Windows installer и GitHub Releases

Базовая предварительная версия задаётся файлом `VERSION`. В GitHub Actions к ней
добавляется номер запуска `windows.yml`: например, `0.1.0-preview.7.28`.
`scripts/build.py` передаёт версию компоновщику Go,
а редактор Windows собирается как GUI application. Worker сохраняет pipe IPC.

`scripts/build-windows-installer.py` требует PASS build/runtime/Go/race/vet/Qt GUI typing
именно на Windows и совпадение версии. Затем он устанавливает Inno Setup 6.7.4
из официального архива с закреплённым SHA-256 в
`packaging/windows/installer-toolchain.json`, компилирует `uniedit.iss` и проверяет:

1. Тихую установку в отдельный путь с пробелами и кириллицей.
2. Побайтное совпадение всех файлов с испытанным build tree.
3. Версию редактора, runtime без PATH SDK и IPC Hello трёх ролей worker.
4. Ввод установленного exe через Windows SendInput: VK_PACKET и RU-раскладка,
   Ctrl+A/C, Right, Backspace, Undo, Save, побайтное совпадение файла и штатный выход.
5. Удаление всех установленных файлов с сохранением добавленного личного документа.

Installer включает оба exe, Qt DLL/plugins, MinGW runtime и лицензии. Он работает
для текущего пользователя без запроса повышения прав, добавляет ярлык меню
программ и предлагает ярлык рабочего стола. Каталоги профиля пользователя не
входят в список устанавливаемых/удаляемых файлов. Стабильный AppId обеспечивает
обновление в тот же каталог. Минимальная версия Windows соответствует Qt 6.12
(Windows 10 1809); целевой бинарь — x64.

Сборку и проверку выполняет `windows.yml`. После успешного завершения всех заданий
основной ветки `release.yml` автоматически скачивает установщик этого запуска,
создаёт тег его версии на проверенном коммите и публикует предварительный выпуск.
Повторная сборка не требуется. Запросы на слияние и остальные ветки выпуска не создают.

Для публикации по существующему тегу сохранён отдельный запуск:

```sh
gh workflow run release.yml --repo drblez/uniedit -f tag=v0.1.0-preview.7.28
```

Сценарий публикации использует установщик успешного запуска для точного коммита,
дополнительно требует `installed_input=PASS`,
сверяет версию/commit/gate/SHA-256, создаёт draft release, загружает `.exe` и
`.exe.sha256`, проверяет серверные digest и публикует release. Уже опубликованные
assets не заменяются; несовпадение требует новой версии. Повторный запуск можно
выполнить через **Publish Windows installer → Run workflow**, указав существующий тег.

Установщик пока не подписан Authenticode. Полная пользовательская/IME приёмка и
нативная macOS-приёмка не объявляются выполненными. Release notes фиксируют эти
ограничения и два отдельных незапущенных Go-профиля (regexp cost и большой JSON).

Локальная проверка компилятора Inno в Wine подтверждает синтаксис/формирование
setup exe; фактический install/uninstall и публикация подтверждаются отдельным CI.

## Подтверждённый выпуск 2026-11-12

[Windows CI 43157510942](https://github.com/drblez/uniedit/actions/runs/43157510942),
коммит `5a8e1ca89fc1cb7b4701dfb5fe0cb428fed9855e`: **PASS**.
SDK/build/runtime/vet, обычные и race Go-тесты, компиляция Inno,
установка в путь с пробелами и кириллицей, совпадение файлов, версия/worker IPC
и удаление с сохранением личного файла прошли. Go: 392 PASS, 0 FAIL, 2 SKIP
в каждом профиле. Два прежних отказа сохранения и новые owner/DACL регрессии прошли.

[Публикация 43159281510](https://github.com/drblez/uniedit/actions/runs/43159281510):
**PASS**, проверены серверные digest обоих assets.
[UniEdit v0.1.0-preview.1](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.1)
опубликован как prerelease, не draft.

Installer: `UniEdit-0.1.0-preview.1-windows-amd64-setup.exe`, 21 963 312 байт.
SHA-256: `484a50717d3660894675fe6855929bc4f6354b039147783b2895f045a117e113`.
Цифровая подпись: NOT_CONFIGURED.

На текущем Linux-хосте дополнительно прошли Go test/race/vet/Staticcheck,
cross-build/vet/Staticcheck Windows platform, GoDoc и Python pydoc; Python 36 PASS,
actionlint для обоих workflows — PASS. Отчёты: `build/reports/windows-owner-*`,
`build/windows/ci-python-tests.log`, `build/github-actions/43157510942/reports`.

## Исправление ввода — v0.1.0-preview.2

[Windows CI 43196690209](https://github.com/drblez/uniedit/actions/runs/43196690209),
коммит `836e4e6e361836dd65db5e0e1265a49ba215ea1b`: **PASS**. Помимо прежних
проверок, Qt GUI gate проверяет новый документ, keyboard/IME/WM_CHAR,
неизменность Scintilla Document, непрерывный ввод и порядок действий.
P95 завершённой перерисовки — до 2,294 мс, максимум 4,174 мс.

Установленный exe получил 200 символов через Windows SendInput (VK_PACKET
и RU-раскладка); Ctrl+A/C, Right, Backspace, Undo, точные bytes Ctrl+S и
штатный exit — **PASS**. Физическая клавиатура и конкретный IME ОС — NOT_RUN.
Подробности и устранённые регрессии: [typing.md](typing.md).

[Публикация 43199239730](https://github.com/drblez/uniedit/actions/runs/43199239730):
**PASS**. [Скачать v0.1.0-preview.2](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.2).
Release — prerelease, не draft; preview.1 сохранён без замены assets.

Installer: `UniEdit-0.1.0-preview.2-windows-amd64-setup.exe`, 21 977 018 байт.
SHA-256: `cd115db804efde21a19c9bf43931748b9cdccad2e58c24294722e7aeca0a8491`.
Серверный digest и hash повторно скачанного release совпадают с испытанным artifact.
Authenticode — NOT_CONFIGURED.
