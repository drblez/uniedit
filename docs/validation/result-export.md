# Экспорт и восстановление результатов (T074)

Проверено 2026-11-09 на текущем Linux-хосте, локальный Btrfs, Go 1.27.3,
Qt 6.12, GCC 16. Поставочные порты используют worker I/O; прямые файловые
адаптеры в fault-тестах остаются тестовыми. C ABI 1.9, IPC 1.4.

Панель экспортирует весь подтверждённый префикс, несмежные выбранные строки
или диапазон глобальных uint64 номеров любой допустимой длины. Копирование
проверяет точный полный размер и aggregate memory admission до native draft;
отказ предлагает файловый экспорт того же префикса. Вывод содержит immutable
имя источника, исходный номер и полный текст; неполный набор имеет явную пометку.
Панель, source и история запросов не нужны для продолжения файлового экспорта.

Private UER1 удерживает store/ledger/payload независимо от панели. UEXP фиксирует
план, UES1 — дисковый выбор, UEJ1 — два чередующихся checkpoint слота. Sync temp
предшествует checkpoint после 1 МиБ либо 1 с работы. Resume проверяет весь
подтверждённый SHA/identities, затем удаляет только собственный неподтверждённый
хвост. Границы могут проходить внутри длинной строки/имени, без повторов вывода.

Отдельные OS locks защищают registry до первой CP и private target до конца
операции. CloseTemp не снимает target lease. Неопределённый Close оставляет
registry lock у worker до его физического выхода. Публикация no-clobber не
перезаписывает существующий путь и требует полного обследования при restart.
Явный отказ сохраняет Discarding до cleanup, Discarded после него, затем снимает
pin; повтор не возрождает вывод и не удаляет destination.

При непроверяемой подготовке до первой CP продолжение запрещено. Явный отказ
после получения exclusive registry lock снимает удержание результатов, сохраняя
непроверяемые временные участники для обследования. Неизвестные схемы/данные
не перезаписываются. «Позже» не меняет удержание.

Подтверждения в `build/reports/`:

- `export-desktop.log`: PASS, 2.219 с. Настоящие Qt-кнопки/диалоги, полный,
  несмежный и диапазонный экспорт/clipboard; существующее назначение сохранено,
  предложен новый путь, повтор дал точные bytes, прежний partial явно отброшен.
- `export-desktop-race.log`: PASS, 39.241 с. Полный/выбранный экспорт прерваны
  после durable CP, панель и весь desktop закрыты, source удалён; новый desktop
  продолжил без дублей. Отдельно startup Discard удалил собственные остатки
  и освободил pin. Эта race-ревизия предшествует добавлению GUI-сценария конфликта;
  сам no-clobber/owner протокол дополнительно проверен race integration.
- `export-final-integration.log`: PASS. Production app adapter/worker resume,
  fault на каждой write/Sync/checkpoint/publication границе, полный/выбранный
  Unicode вывод, cancellation проверки SHA, подмена/укорочение temp, stale
  generation/выбор, long-prefix resume, torn journal/registry slots, неизвестная
  схема, дисковый выбор 100001 ID, повтор Discard после каждой CP границы.
  Native cleanup повторён после unlink temp, lease и rmdir. Независимые процессы
  не получают registry lock до подтверждённого Close прежнего file owner.
- `export-native.log`, `export-native-ubsan.log`: PASS, 7 Qt проверок; preview
  bounded, точные uint64 ID, ownership payload при backpressure, отсутствие UBSan.
- `results_test-address-leaks.txt`, `export-native-lsan.log`: PASS, 7 проверок,
  ASan/LeakSanitizer вне ptrace sandbox, утечек не обнаружено.
- `export-go-all.log`, `export-vet.log`, `export-staticcheck.log`: PASS.
  `export-app-build.log`: бинарь приложения пересобран с новым ABI.
- Platform и worker перекрёстно скомпилированы для Windows amd64 без cgo;
  это подтверждение Go-контрактов, не нативной работы NTFS/GUI.

Offscreen Qt не подтверждает физический ввод/IME/системный clipboard другой ОС.
SC-004–SC-006, 1 ГиБ/миллион строк/100 переходов и общий ресурсный профиль
остаются отдельной приёмочной T076; этот отчёт не объявляет их PASS.
