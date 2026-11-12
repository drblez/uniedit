# Непрерывный ввод и опыт Notepad++

Замечание владельца от 2026-11-12: Windows preview.1 из установщика тормозит
при наборе **в новом документе**, строка перерисовывается и скачет.
Готовность редактора определяется этим пользовательским сценарием; прежний
native-only тест с немедленным фиктивным ACK не проверял State/Go путь.

## Регрессии и исправления

- Полный Linux Qt→Go→State baseline: обычная буква mean 171 мс; IME mean 294 мс,
  повторная проекция. Из 16 быстрых IME commit сохранялся только первый.
- Bounded provisional IME использует тот же ACCEPT, что клавиатура. IME context
  не объявляется readonly из-за временного ожидания ACK.
- За одной in-flight правкой хранится один bounded preview ≤256 КиБ. Показ
  символов не ждёт диска. Публикация preview ждёт ACK; Save/Copy/Undo/Close и
  другие действия следуют после накопленного ввода. При Resolve callbacks
  неопубликованного preview переигрываются после восстановления проекции.
- Корректная UTF-8 карта Windowed обновляется по immutable metadata и уже
  показанному тексту; повторного raw чтения и замены Scintilla Document нет.
  Другие кодировки/invalid/synthetic страницы проходят прежнюю сверку проекции.
- Убраны замер памяти после каждой буквы, повторные открытия raw store для
  заведомых краёв piece и обновления неизменных Full metadata после каждой буквы.
  Файловый протокол, Sync и барьеры сохранения сохранены.
- New/Open и смена вкладки передают фокус документу; замена Browse на Editor
  сохраняет фокус. Разрешение IME обновляется после загрузки проекции и SetInput.
  Тест ввода больше не устанавливает фокус за приложение.
- Действия Save/Undo/Select All/Wrap возвращают допуск следующей клавиши только
  после полного завершения. Проверяется очередь действий без пауз между ними.
- Закрытие ждёт уже принятую State-операцию и отменяет ожидание Save As;
  следующий запуск восстанавливает набранный текст.
- Esc поиска не отменяет короткий независимый external tick. Если отмена поиска
  завершила общий readonly worker, проверка metadata повторяется следующим
  тиком, без ложного сообщения об ошибке исходного файла.
- Scintilla Qt использует модификаторы сохранённого QKeyEvent, а не глобальное
  состояние клавиатуры при поздней обработке. Иначе следующий Ctrl+A/C менял
  прежний Backspace на Ctrl+Backspace, а Ctrl/Shift меняли стрелки и подавляли
  сохранённый текст. Три отдельные регрессии воспроизвели ошибки до исправления
  и прошли после него. Patch и исходный файл закреплены SHA-256 в manifest;
  подготовка исходников проверяет и применяет diff без изменения Qt.

## Проверки

`integration/qt/typing_test.go` проверяет одинарные клавиши и IME, burst, новый
буфер через New, 100 символов с периодом 50 мс, paint, устойчивость Document,
Save As, Backspace, Undo, Save и карту wrapped Windowed после следующей правки.
Windows дополнительно доставляет WM_CHAR через Windows QPA.

Профиль отзывчивости использует принятую в SC-005 границу: p95 ≤100 мс и отсутствие
непрерывной блокировки >1 с. Измерение — от GUI доставки клавиши до Paint с её
символом; время фиксации в State измеряется отдельно и не выдаётся за paint.

Завершение Paint измеряется отложенным callback **после** paintEvent, а не входом
в eventFilter перед рисованием. Проверки Linux 2026-11-12:

- Новый документ, headless Qt + race: 100/100 символов в каждой серии;
  p95 1,451 мс (Qt key), 1,437 мс (IME), максимум 1,780 мс, Document неизменен.
- Настоящее окно Wayland/GTK3 на этом хосте + race: p95 4,875/1,607 мс,
  максимум 8,226 мс. Save As, Backspace, Undo, Save, естественный фокус и
  последовательность Ctrl+A/C → Right → Backspace → Ctrl+A/C — PASS.
- Burst IME, карта Windowed, порядок быстрых действий и восстановление после
  закрытия с Save As — PASS под race.
- После patch модификаторов: 31 нативный Qt-набор, 233 PASS, 0 FAIL.
  Go, Go race, vet, staticcheck — PASS; Python — 37 PASS.
  Полный Qt-прогон после исправления Observe: 94 PASS, 8 SKIP, 0 FAIL (268,907 с).
  SKIP — отдельные явные performance/crash-профили, не тесты исправленного ввода.
  В полном прогоне нового документа p95 1,607/1,517 мс, максимум 2,523 мс.
- Отмена поиска и checkpoint двух документов: 3 серии × 10 отмен — PASS под race.

Нативный Windows CI `43181547817` прошёл Qt keyboard/IME/WM_CHAR (100/100,
Document неизменен), но **не прошёл** ввод установленного exe: команды доходили,
символы отсутствовали. Этот installer не опубликован. После исправления фокуса
и IME run `43189583175` прошёл ввод **установленного exe** через VK_PACKET и RU
раскладку (200 символов), но выявил ошибку модификаторов Backspace. GUI gate:
p95 завершённого paint 2,210/2,141/2,332 мс (keyboard/IME/Windows WM_CHAR),
максимум 20,875 мс, Document неизменен. На этом этапе installer не публиковался; окончательный
gate после исправления модификаторов выполнен в run `43196690209` (ниже). Прежние метрики до Paint не
выдаются за измерение завершённой перерисовки.

Run `43193647682`: Go/race/vet PASS, keyboard paint p95 1,640 мс, но Save As
заблокирован самим harness: синхронный Observe заполнил его очередь, пока тест
не читал прогресс. Локальное воспроизведение при 100 мс между клавишами:
`очередь observer: 256/256`, затем тот же отказ. Исправлено чтение событий во время
набора и drain; ёмкость не увеличена. Добавлена серия `observer_progress`, которая
до исправления падала, после него прошла (100/100, Save/Backspace/Undo/Save).
Этот отказ harness устранён до итогового Windows PASS; installer этого отказавшего run не публиковался.

Дополнительная диагностика поставочного exe из `43193647682` в Wine остановилась
до ввода на `worker AccessDenied (operation=1 request=2)` при initialize State.
Она не считается нативной Windows проверкой и не подтверждает ввод/Save в Wine.

Для installer обязательны `qt-typing` на нативном Windows Qt и отдельный
`scripts/windows_typing.py` **для установленного exe**: настоящий SendInput,
русский paced ввод через VK_PACKET и настоящую RU-раскладку, Ctrl+A/C, Backspace,
Undo, Ctrl+S и штатный выход. Тест запускает
свой процесс и изолированный профиль, проверяет весь сохранённый файл.

Физическая клавиатура, конкретный IME Windows и пользовательская проверка на
машине владельца — NOT_RUN. [v0.1.0-preview.2](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.2) опубликован как prerelease.

## Итоговый нативный Windows gate

[Windows CI 43196690209](https://github.com/drblez/uniedit/actions/runs/43196690209),
commit `836e4e6e361836dd65db5e0e1265a49ba215ea1b`: **PASS**.

- Go, Go race, vet, Qt GUI typing, build/runtime, install/uninstall — PASS.
- Новый документ: keyboard/IME/WM_CHAR по 100 символов, p95 завершённого
  paint 2,209/2,165/2,294 мс, максимум 4,174 мс. Scintilla Document неизменен.
- Серия `observer_progress`: 100/100, p95 2,292 мс; Save As и shutdown — PASS.
- Установленный exe: SendInput VK_PACKET 100 символов и RU-раскладка ещё 100;
  Ctrl+A/C → Right → Backspace → Ctrl+A/C, Undo, точные bytes Ctrl+S и
  штатный exit — PASS. Runtime запущен без PATH SDK, профиль изолирован.
- Физическая клавиатура, конкретный IME ОС и пользовательская приёмка — NOT_RUN.

Installer SHA-256: `cd115db804efde21a19c9bf43931748b9cdccad2e58c24294722e7aeca0a8491`.

[Публикация 43199239730](https://github.com/drblez/uniedit/actions/runs/43199239730):
**PASS**. Release опубликован (prerelease, не draft); серверный digest совпадает
с испытанным installer. Asset: `UniEdit-0.1.0-preview.2-windows-amd64-setup.exe`,
21 977 018 байт. Повторное скачивание опубликованных assets подтвердило тот же
SHA-256 установщика и checksum-файла. Preview.1 не изменялся.

## Геометрия текста preview.3

В ISPF Enhanced колонка строковых команд расширяла margin Scintilla до 54 px,
а ACK каждого ввода сбрасывал его до 18 px. Получался сдвиг текста на 36 px.
Теперь одна функция учитывает резерв колонки и естественную ширину номера.

[Windows CI 43286246474](https://github.com/drblez/uniedit/actions/runs/43286246474),
commit `41263a6`: все шесть профилей windows11/Fusion × 100/125/150% — PASS.
Проверяются координаты viewport/text/XOffset и обе границы raster статической
строки при перерисовке во время русского ввода. Физическая Windows 11 владельца
отдельно не проверена. Общий CI этого run — FAIL: восстановление layout и путь
Windows test executable; installer не опубликован.

Итоговый [Windows CI 43291817049](https://github.com/drblez/uniedit/actions/runs/43291817049),
commit `f37db60`: **PASS**. Все шесть профилей повторно прошли.
DPR 1000/1250/1500 подтверждён; в каждом профиле обе границы raster, text origin,
viewport и XOffset имеют смещение **0 px**, потерянных raster samples — 0.
Для обычной нумерации 32 samples, для колонки команд 59–65 samples.
47 нативных тестов диалогов и сценарии сохранения состояния — PASS.
Установленный exe: 200 символов VK_PACKET/RU, clipboard/Backspace/Undo/Save/exit
— PASS; install/uninstall — PASS. SHA-256 preview.3:
`277792962c95e046edb41b31a8050a9d74ba840ea3eb488cc3f97ed9437f79bc`.

[v0.1.0-preview.3](https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.3)
опубликован (prerelease, не draft), installer — 21 997 846 байт. Серверный digest
совпадает с приведённым SHA-256 и скачанным артефактом успешного CI.

Workflow публикации `43294988455` остановился: фильтр API `status=success` не
вернул новый успешный run. Прямой GET `/actions/runs/43291817049` подтвердил
completed/success, push, `.github/workflows/windows.yml` и точный SHA `f37db60`.
После этой проверки штатный `publish-windows-release.py` успешно опубликовал
уже скачанные CI assets с проверкой commit/install/input gate, hash installer,
checksum и обоих серверных digest. Условия публикации не ослаблялись, assets
предыдущих выпусков не менялись. Доказательство прямой проверки —
`build/preview3-ci-run.json`.
