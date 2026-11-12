# Windows: контракты и границы подтверждения

Конституция 3.1.0; платформа Windows без обязательной версии ОС и матрицы
архитектур. Основные проверки выполняются на текущем Linux-хосте.
2026-11-12 дополнительно настроен нативный Windows GitHub Actions:
[сборка и результаты](github-actions.md). Сборка, runtime и vet прошли;
обычные и race Go-тесты дали 385 PASS, 2 FAIL, 2 SKIP каждый.
Из шести сценариев, отказавших под Wine, четыре прошли на Windows, два
теста сохранения отказали с ErrSaveAsRequired. Полная GUI/IME приёмка остаётся
**NOT_RUN**. Отдельный пользовательский стенд не требуется.

После исправления owner профиль проверен повторно:
[CI 43157510942](https://github.com/drblez/uniedit/actions/runs/43157510942) — PASS,
Go/race по 392 PASS, 0 FAIL, 2 SKIP. Сборка, runtime, vet и установка/удаление
installer — PASS. [Preview release](windows-installer.md) опубликован.

## Проверенные контракты

`python3 -m unittest discover -s scripts/tests -v`: 28 PASS
(`build/reports/quality-python.log`). Проверяются единый Qt/CGO MinGW-w64
13.1 kit, отклонение MSVC/другой версии/несовпадающих C/C++ targets,
полнота официального Core5Compat patch, hashes SDK, отсутствие shell expansion
в окружении, состав package-manifest и отказ при коллизии runtime-файлов.

```sh
. build/env.sh
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o build/cross/windows/ ./internal/platform ./internal/source ./internal/session
```

Три test binaries успешно собраны; `windows-cross.log`. Это граница компиляции
Go/Win32 metadata, не CGO/Qt release package и не запуск тестов на Windows.
Фактический продукт использует CGO=1, согласованный Qt/MinGW и оба бинаря.

`TestWindowsReplaceDocumentedPartialOutcomesKeepUncertainty` проверяет модель
ReplaceFileW, включая 1175/1176/1177, отсутствие ответа и неоднозначную публикацию.
Неизвестный исход сохраняется неизвестным и не превращается в Cancelled/Saved.
Альтернативные потоки данных (ADS) при сохранении игнорируются: агент безопасности
асинхронно добавляет их в файлы тома. `TestWindowsSaveIgnoresAlternateDataStreams`
сохраняет файл с ADS у исходного, временного и опубликованного файла и сверяет
основной поток; ReplaceFileW переносит в результат именованные потоки замещаемого
файла, которых нет у замещающего. `TestWindowsSaveWithAlternateDataStreamRejectsChangedContent`
подтверждает, что при ADS изменённый исходник отклоняется как Conflict.
Save/WAL/export fault-модели покрывают Write,
ENOSPC, Sync, Close, checkpoint и publication; реальные Btrfs исходы отделены
от NTFS модели в `resilience.json`. Реальные DACL/ACL/sharing/ReplaceFileW
сохраняются нативными tests с Windows build tag, на Linux они не выполнялись.

## Поставка и интерфейс

`packaging/windows/package.ps1 --build build --output build/packages/uniedit`
передаёт аргументы общему `scripts/package.py`. На Windows он проверяет SDK и
полный quality gate, собирает runtime через windeployqt того же kit, включает
`uniedit.exe` и `uniedit-worker.exe`, проверенный Core5Compat, Qt plugins и
лицензии. Требуется локальный подготовленный SDK/licensing inventory.
Подпись signtool выполняется только при настроенном `UNIEDIT_SIGN_IDENTITY`.
Без него статус NOT_CONFIGURED; ключи в Git не хранятся.

Механизм deployment следует [Qt Windows Deployment](https://doc.qt.io/qt-6/windows-deployment.html).
Первый Windows CI дополнительно подтвердил запуск windeployqt и runtime с
поставленными DLL без SDK в PATH. Реальная цифровая подпись остаётся NOT_RUN.

Общая последовательность modal IME→WAL, клавиши, conflict detection shortcuts,
Unicode FileSource и смешанные EOL проверяются Qt/Go на текущем хосте.
Ожидаемые Windows различия видны в меню через Qt shortcuts; нативные сочетания,
file dialogs, clipboard, drag/drop и IME Windows не проверены. Восстановление
не зависит от успешности системного диалога и не разрешает стирать неизвестный WAL.
