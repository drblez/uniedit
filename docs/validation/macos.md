# Проверки на macOS и их границы

Сборка с установленным Qt описана в [инструкции macOS](../build-macos.md).
На macOS 13.5.1 x86_64 с Qt 6.7.3 и Go 1.27.3 проверены сборка приложения,
настройки шрифтов и обозначения окончаний строк в настоящих окнах Qt.
Результаты находятся в [проверках настроек](settings.md#обозначения-окончаний-строк-и-шрифт-интерфейса).
15 ноября 2026 года обе программы собраны в отдельной копии репозитория с
Apple Clang 14.0.3 и Python 3.14.5. `--check-runtime` завершился с кодом 0.
Прошли 44 проверки сборки и 7 тестов настроек шрифтов Qt.
Ниже сохранены результаты первоначальной проверки общих контрактов на Linux.

Конституция 3.1.0; macOS без обязательной версии ОС и матрицы архитектур.
Проверки выполняются на текущем Linux-хосте. Нативные AppKit/Qt, .app launch,
APFS, системные меню/IME/clipboard: **NOT_RUN**. Отдельный хост не требуется.

## Общие контракты

28 Python contract tests прошли (`quality-python.log`): SDK/patch hashes,
согласованный macx-clang kit, несовпадающие targets, безопасное окружение,
оба бинаря/runtime/лицензии в манифесте и отказ при коллизии файлов.

`cmd/uniedit/main.go` вызывает runtime.LockOSThread первой операцией main;
жизнь QApplication остаётся на этом потоке. `native/ui/bridge.cpp` проверяет
QThread и на Darwin pthread_main_np. Контракт ABI WrongThread проверяется
тестами C++ на текущем хосте. Это не доказательство поведения AppKit на macOS.

модели сохранения, WAL и экспорта проверяют сохранность подтверждённых данных при ошибках
Write/Sync/Close, конфликте и неизвестном исходе. Unix capability/no-follow,
приватные права, Unicode пути и no-clobber фактически проверяются на Btrfs.
`resilience.json` явно отделяет APFS contract-only от actual Btrfs.
APFS durability/metadata и системные права этими тестами не подтверждены.

Проба CGO=0 cross-compile (`macos-cross.log`) выявила несовпадение uint16/uint32
у stat.Mode; исправление приводит mode к общему uint32 перед сравнением прав.
Darwin CollectMemory использует Mach/libproc/sysctl и требует CGO и SDK целевой платформы.
Поэтому CGO=0 сборка всей platform не объявляется PASS. Отдельный
`GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go test -c -o build/cross/macos/source.test ./internal/source`
успешно создаёт source.test (`macos-source-cross.log`). Это только Go codec/source
граница, без исполнения Mach/AppKit/Qt и без готового приложения для macOS.

## Bundle и интерфейс

`packaging/macos/package.sh --build build --output build/packages/uniedit`
вызывает общий упаковщик. На macOS он создаёт UniEdit.app с Info.plist,
главным executable и helper в Contents/MacOS. macdeployqt включает frameworks
и плагины Qt; дополнительный helper передаётся явно. Проверенный Core5Compat
копируется из SDK, его load commands переводятся в bundle paths, окончательные
контрольная сумма сохраняются в manifest. Абсолютные зависимости на build SDK отвергаются.

Механизм deployment следует [Qt macOS Deployment](https://doc.qt.io/qt-6/macos-deployment.html).
Подпись codesign/verify выполняется только с локально заданным
`UNIEDIT_SIGN_IDENTITY`; отсутствие ключа — NOT_CONFIGURED. Нативный запуск
macdeployqt, relocation, подпись и notarization пока NOT_RUN. Contract test
entrypoint не считается готовым подписанным .app.

Платформенные замены клавиш задаёт Qt; common action IDs и модель документа
сохраняют смысл действий. Текущий Linux прогон modal WAL/IME commit,
clipboard/drag/drop, profile switch и Unicode проверяет общий маршрут.
Физический ввод, системные меню/диалоги и IME macOS не проверены.
Сеть не нужна для основных операций; реальный seccomp offline относится к Linux,
не к sandbox macOS. Откат сохраняет весь state-root и не меняет неизвестную схему.
