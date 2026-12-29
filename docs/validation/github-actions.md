# Windows-сборка на GitHub Actions

[Сборка от 16 ноября 2026 года](https://github.com/drblez/uniedit/actions/runs/43806784427)
для коммита `ba6a73c` пройдена: запуск, Go, проверка гонок, vet, ввод текста,
сохранение подсветки, шрифты, номера строк и графический буфер. Установка,
удаление, ввод и открытие файлов установленной программой проверены.
Иконка содержит девять размеров и включена в приложение и установщик.

[Workflow Windows build and tests](https://github.com/drblez/uniedit/actions/workflows/windows.yml)
использует стандартный GitHub-hosted runner `windows-2025` amd64. Это нативная
Windows-среда, поэтому проверки DACL/ADS/ReplaceFileW выполняются вне Wine.

Запуски происходят при push в `codex/001-uniedit-editor`, `main`, `master`,
при pull request и вручную через **Actions → Windows build and tests → Run workflow**.
Изменения только Markdown/документации не запускают автоматическую сборку.
Новый запуск той же ветки отменяет предыдущий незавершённый.

Установщик доступен в артефакте `uniedit-windows-installer-<commit>`, приложение
с DLL — в `uniedit-windows-amd64-<commit>`. Артефакты хранятся семь дней;
для скачивания нужен вход в GitHub. Запуск проверяет выбор и сохранение языка
подсветки, шрифты и номера строк, меню языка и графический буфер в настоящих
окнах Windows. Отказ любой из этих проверок запрещает создание установщика.

## Что выполняется

1. Устанавливаются Go 1.27.3 и Python 3.14.0.
2. `scripts/setup-windows.py` загружает Qt 6.12.0, MinGW GCC 15.1.0,
   CMake, Ninja и pkgconf. Архивы закреплены URL/SHA-256 в
   `third_party/windows-toolchain.json`; хеш проверяется и после восстановления кэша.
3. Исходные зависимости проверяются по `third_party/manifest.json`.
   Core5Compat собирается с обязательными исправлениями. Создаётся отдельный
   Windows inventory; Linux inventory не заменяется.
4. `scripts/build.py` собирает оба приложения и раскладывает Qt/MinGW DLL/plugins.
5. `scripts/test-windows-ci.py` проверяет среду выполнения без DLL SDK в PATH и IPC Hello
   трёх ролей worker. Затем независимо выполняются `go test ./...`,
   `go test -race ./...` и `go vet ./...`. Тестовый кэш отключён через `-count=1`.
6. Сохраняются бинарные файлы с лицензиями и фактическими отчётами тестов.

Go-тесты включают шесть Windows-сценариев сохранения/экспорта, которые отказали
под Wine. Ошибки не игнорируются и не переводятся в успешный статус.
На Windows исправления применяются через `git apply` с полным контекстом.
Его рабочий каталог изолирован от внешнего Git checkout через
`GIT_CEILING_DIRECTORIES`, чтобы пути staging не пропускались молча.
После четырёх исправлений байты исходников и тестов сверены с проверенным
результатом GNU patch на Linux; различались только резервные `.orig` файлы GNU patch.
Полный набор проверок выполняется отдельно командой `scripts/check.py`. Он
включает интеграционные тесты Qt, фаззинг и прогоны с санитайзерами.

Внутри средства запуска после подготовки SDK те же действия можно выполнить вручную:

```powershell
python scripts/setup-windows.py --output build/ci/windows --github-env
# В GitHub Actions окружение из GITHUB_ENV применяется к следующему шагу.
python scripts/build.py --output build/ci/windows/product --jobs 2 --emit-env powershell
. ./build/ci/windows/product/env.ps1
python scripts/test-windows-ci.py --build build/ci/windows/product
```

## Где скачать результат

Внизу страницы конкретного запуска, в разделе **Artifacts**:

- `uniedit-windows-amd64-<commit>` — оба `.exe`, DLL/plugins, лицензии и `CI-TESTS.json`;
- `windows-reports-<run>` — инвентарь SDK, отчёты сборки, runtime, обычных Go-тестов,
  race и vet. Файл `windows-ci.json` содержит статусы и имена упавших тестов.

Архив сборки доступен и при последующем отказе тестов, если сборка завершилась
успешно. Статус тестов нужно смотреть в запуске и `CI-TESTS.json`.
Это артефакт CI; официальный release автоматически не публикуется.
Срок хранения артефактов — семь дней. Права workflow ограничены чтением
репозитория, Actions закреплены точными commit SHA; дополнительных secrets нет.

Для приватного репозитория стандартные runner используют доступные минуты
GitHub Actions аккаунта. Настройки оплаты и лимиты аккаунта workflow не меняет.
См. [справочник GitHub-hosted runners](https://docs.github.com/en/actions/reference/runners/github-hosted-runners).

## Первый полный запуск, 2026-11-12

[Запуск 43149784758](https://github.com/drblez/uniedit/actions/runs/43149784758),
коммит `d31c49fe0eddafd8547d69204a77eb3d7b7162b7`, длительность 14 минут 58 секунд:

| Проверка | Фактический результат |
| --- | --- |
| SDK и исправленный Core5Compat | PASS |
| Сборка обоих `.exe` и deployment | PASS |
| Runtime без DLL SDK в PATH; три сообщения `Hello` от рабочих процессов | PASS |
| Обычные Go-тесты | 385 PASS, 2 FAIL, 2 SKIP |
| Go-тесты с `-race` | 385 PASS, 2 FAIL, 2 SKIP |
| `go vet ./...` | PASS |
| Архив сборки и диагностические артефакты | Загружены |

Два FAIL в обоих профилях:

- `TestWindowsSaveRealReplacementKeepsDACLAndIndependentBackup`;
- `TestWindowsSaveIgnoresAlternateDataStreams`.

Оба завершаются внутри `prepareWindowsSave` с сообщением
«требуется сохранение в новый локальный файл». Эти отказы воспроизводятся на
нативной Windows; последующая диагностика локализовала проверку владельца.
Остальные четыре сценария из шести отказавших под Wine на Windows прошли.
Два SKIP относятся к отдельным профилям `TestRegexpCostProfile` и
`TestJSONDiskBeyond256MiB`, а не к Windows file tests.

Общий статус запуска **FAIL** из-за указанных тестов; сборка доступна в
`uniedit-windows-amd64-d31c49fe0eddafd8547d69204a77eb3d7b7162b7` (около 28 МБ).
Отчёты скачаны локально в `build/github-actions/43149784758/reports`.

## Диагностика владельца исходного файла

[Запуск 43153780911](https://github.com/drblez/uniedit/actions/runs/43153780911)
в отдельной ветке `ci/windows-save-probe` завершился за 55 секунд. Проверка
использовала тот же `windows-2025`, обычный файл через `os.WriteFile` и тот же
WindowsSaveBackend; Qt и production-код не изменялись.

- Исходный файл: одна ссылка, атрибуты `0x20` (ARCHIVE); `info` проходит.
- Владелец созданного файла: `S-1-5-32-544` (Administrators), отличается от SID
  пользователя процесса. `metadata` и `CheckDestination` возвращают
  `ErrSaveAsRequired` из-за строгой проверки `owner.Equals(userSID)`.
- После явного задания owner равным SID пользователя при тех же атрибутах и
  содержимом обе проверки проходят.

Таким образом, фикстуры двух тестов не обеспечили условие «файл текущего
владельца», которое требует реализованный профиль сохранения. Это не результат
проверки ReplaceFileW, сохранности DACL или поддержки ADS: отказ возникает раньше.
Контрольный запуск не означает, что два исходных теста или весь CI уже исправлены.
Подробный лог: `build/windows/github-save-probe.log`.

## Исправление, установщик и выпуск

[Windows CI 43157510942](https://github.com/drblez/uniedit/actions/runs/43157510942)
для `5a8e1ca`: **PASS**, обычные тесты Go и тесты с проверкой гонок — 392 PASS, 0 FAIL, 2 SKIP каждый, runtime/vet — PASS.
Оба отказавших теста исправлены с сохранением исходного владельца; inherited и
protected DACL, ADS, смена владельца и ошибки до/после публикации проверены нативно.

Добавлена нативная проверка установщика install/runtime/uninstall, тоже PASS.
Артефакт `uniedit-windows-installer-<commit>` содержит setup exe, SHA-256,
installer.json и release notes. Workflow `release.yml` использует successful
run точного SHA тега, сверяет digest и публикует готовый draft.
Предварительный выпуск
[v0.1.0-preview.1](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.1)
опубликован; [подробности проверки установщика](windows-installer.md).
