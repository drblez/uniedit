# Оформление 3270

Поручение владельца от 10 ноября 2026: приблизить интерфейс к современным
3270 приложениям, использовать похожий шрифт с русским алфавитом, убрать
дублирующую панель действий. Фаза 14, T148–T151.

## Реализация

Встроен **IBM 3270 Regular v3.0.1**, исходный выпуск
[rbanffy/3270font](https://github.com/rbanffy/3270font/releases/tag/v3.0.1).
Файл `native/ui/fonts/3270-Regular.ttf` не изменён. SHA-256 файла/архива и URL
записаны в `SOURCE.json`, исходная BSD-3-Clause — в `LICENSE.txt`. Шрифт находится
в Qt resource статического native архива; Q_INIT_RESOURCE удерживает object
при cgo link. Сеть и системная установка шрифтов при запуске не нужны.

Qt проверяет собственный face через QRawFont: все А–Я/а–я и Ё/ё должны быть
доступны без font fallback. Выбран Regular 12 pt с учётом DPI и полной hinting;
латиница/кириллица имеют одну ширину. Для остальных письменностей сохраняется
обычный Qt font fallback. Все видимые режимы используют этот же face.

Fusion, QPalette и прямоугольные Qt поля создают общий greenscreen характер.
Тёмный фон `#000904`, обычный текст `#66ff66`; cyan `#78dce8`, синий, белый,
жёлтый, красный и magenta различают подписи, значения, синтаксис и статусы.
Scintilla использует блочный курсор, инверсное выделение, тёмные margins и
приглушённую строку курсора. Никаких изменений root/history или повторного
Lex для одной смены палитры не требуется.

Цвета текста **не ограничены семью цветами 3270**: StylePalette по-прежнему
принимает любые 24-bit RGB. Стандартная тема использует близкие оттенки, но
различает JSON/XML/log роли подходящими цветами, bold/underline. Ошибка красная,
предупреждение жёлтое, строки magenta, числовые значения жёлтые, теги cyan.
Пользовательская тема/редактор настройки палитры этим изменением не добавляются.

Удалены две дублирующие панели действий Open/Save/Find/Undo/Browse под главным
меню и дополнительный декоративный заголовок. Действия/сочетания остались в
общем меню; поле Command включается профилем ISPF Enhanced и остаётся рабочим
полем, а не дополнительным меню. Qt file pickers наследуют оформление
приложения; оконная декорация определяется ОС.

## Проверка реального окна

`TestDesktop3270RussianTypeface` запускает реальный Go/Qt/worker маршрут
для Full, Windowed и Browse. QRawFont подтверждает 66 русских букв и семью
IBM 3270 без fallback, QFontMetrics — одинаковую ширину Latin/Cyrillic.
После применения реальной semantic подсветки PNG захватывает **только своё
окно**; SelectAll и оформление не меняют исходный файл. Три случая PASS,
общая длительность предварительного прогона 4,58 с.
Повтор на реальном дисплее хоста с packaged runtime/worker: **PASS**,
4,824 с. Итоговые снимки `build/reports/3270-native/3270-EditFull.png`,
`3270-EditWindowed.png`, `3270-Browse.png` также визуально проверены.

Снимки: `build/reports/3270/3270-EditFull.png`, `3270-EditWindowed.png`,
`3270-Browse.png`. Визуально проверены кириллица, цветные роли, тёмная поверхность,
отсутствие дублирующих полос и одинаковое начертание режимов. Снимки создаются
на синтетическом JSON, пользовательские документы/экран не захватываются.

```sh
. build/env.sh
UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker" \
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" \
UNIEDIT_THEME_SCREENSHOT_DIR="$PWD/build/reports/3270" \
build/bin/terminal-qt.test -test.v -test.run '^TestDesktop3270RussianTypeface$'
```

## Отмена операций

Первый общий Qt прогон выявил два прежних сбоя в конкурирующих отменах:

- OpenStore возвращал typed nil `*RemoteFile` как ненулевой `StoreFile`; deferred
  Close вызывал panic. Общий адаптер открытия теперь возвращает nil interface
  при отсутствии capability и сохраняет настоящий owner даже вместе с ошибкой.
  Адаптер используется редактированием, поиском и подсветкой. Детерминированный
  `TestRemoteStoreCancelledOpenHasNoTypedNil` с реальным worker: PASS.
- После Cancel readonly reader мог удерживать fence общего тома к началу
  shutdown. До State checkpoint/Close теперь выполняется существующий
  RecoverReadOnly с физическим Wait/inspection; здоровый фон не отменяется
  перед сохранением документов. Ошибки Wait/обследования остаются ошибками.

`TestJSONCancelBeforeCommit` и `TestXMLCancelInsideToken`: по 10 повторов,
20/20 PASS, включая обязательный shutdown каждого сеанса. Лог:
`build/reports/terminal-cancel-fixed.log`. Диагностический код удалён.

## Документация исходников

Соответствие конституции **3.1.0**: новый Qt API документирован Doxygen,
внутренние функции и причины resource/ownership решений пояснены рядом с кодом.
`go doc -all ./internal/app.RemoteEditStorage` отрендерил контракт StoreFile;
артефакт `build/reports/3270/api-store.txt`. LLVM clang-doc **23.1.3** обработал
`terminal_theme.h` с `--doxygen --format=html`: PASS, функции/параметры/результаты
присутствуют в `build/reports/3270/api-theme-html/html/uniedit/index.html`.
MD backend установленного clang-doc не содержит шаблонов; использован его
работающий HTML/JSON backend без изменения системных файлов.

## Итоговая приёмка

Полный quality gate **PASS**: 17 шагов, исходники не менялись во время
проверок. Go test/vet/Staticcheck 0.8.2/race, Python, реальные workers,
Qt-регрессия (247,128 с), upstream XPath и четыре fuzz цели прошли.
Все 22 native набора в normal/ASan/UBSan: по 129 passed, 0 failed, 0 skipped.
Leak sanitizer не заявляется (`detect_leaks=0`). T150 выполнена.

Source SHA-256: `369322ace32379093c970253dad6a08dc20e26aa1c9f86d733d00c32587e19c6`.
Linux package manifest SHA-256:
`d0f6626f15ad95927639bd6194349e255fcc194e3137cd718507c7c93ce35928`.
Пакет содержит 443 файла; подпись NOT_CONFIGURED.

### Измерения после оформления

Отдельные отчёты `build/theme-validation/reports` сохраняют новые пробы, не
переписывая исходные P1/P2 performance hashes. Сводка с SHA-256 отчётов и
бинарей: `build/reports/terminal-theme-performance.json`. Это повтор затронутых
визуальных режимов; остальные исторические performance профили не переизмерялись.

- 64 МиБ, 100 вводов, root/history и Full→Windowed→Full: PASS; p95
  **32,555 мс**, максимум **40,280 мс**. Sampled RSS дерева **524,5 МиБ**;
  этот E0 профиль не является Browse-профилем с бюджетом 512 МиБ.
- Browse, включая поиск в строке 100 МиБ с дальним hit: PASS.
- Девять сочетаний Full/Windowed/Browse и slow/error/memory подсветки: PASS,
  по 100 UI проб; наибольший GUI gap **98,948 мс**.

| Browse | Первый экран, с | Полный поиск, с | Cancel, мс | UI p95, мс | RSS дерева, МиБ |
|---|---:|---:|---:|---:|---:|
| 1 ГиБ | 0.353 | 23.504 | 5.975 | 13.783 | 133.23 |
| 4 ГиБ | 0.353 | 46.080 | 5.849 | 18.285 | 124.64 |

### Поставка и реальный дисплей

Новый пакет находится в `build/packages/uniedit`; предыдущий сохранён как
`build/packages/uniedit-before-3270`. Шесть запусков launcher/прямого ELF
`--help`, `--version`, `--check-runtime` из отдельного каталога без SDK env:
PASS, `package-standalone.json`. Все 443 файла manifest проверены перед
native приёмкой. Linux GUI: пять сценариев PASS, **19,233 с**, 33 наблюдённых
процесса, после выхода живых **0**, sampled RSS **145,38 МиБ**.
`terminal-theme-native.json` отдельно подтверждает русский face/равную ширину
и PNG трёх режимов на реальном дисплее.

T151 выполнена. Физическая клавиатура, системный IME daemon и native
Windows/macOS остаются NOT_RUN; SC-001 остаётся NOT_RUN по решению владельца.
Текущий прогон не повторял seccomp/ptrace и crash-профили: их прежние результаты
сохранены как исторические, а отмена/завершение повторены текущим quality gate.

Старые отчёты до изменения оформления сохранены отдельно в
`build/history/pre-3270/reports`; их числа не выдаются за новые измерения.

## Панели ISPF и шрифт всех элементов — 2026-11-10

Фаза 16, T159–T165. `applyTerminalTheme` вызывает `QApplication::setFont` после
`setStyleSheet`: первая установка stylesheet создаёт QStyleSheetStyle и заново
заполняет хеш шрифтов по классам из темы платформы, а `setFont` без имени класса
этот хеш очищает. Шрифт IBM 3270 получают меню и подменю, строка состояния,
подсказки, заголовки доков, таблицы, деревья и раскрывающиеся списки. Диалоги
заменены панелями ISPF по [макетам](../../specs/001-uniedit-editor/contracts/ispf-panels.md);
приложение не создаёт QFileDialog, QMessageBox и QInputDialog.

Проба `ue_probe_theme_snapshot` проверяет `QApplication::font(className)` для
21 ключа хеша шрифтов и шрифт каждого виджета приложения;
`ue_probe_answer_dialog` отвечает панелям вводом пути в поле «Имя файла»,
щелчком по пункту выбора, номером в поле «Выбор ===>», значением в поле ввода
и клавишей F12.

Хост: Windows 11 Pro 10.0.22631, Qt 6.12.0, MinGW-w64 13.1, Go 1.27.3.

- Сборка `python scripts/build.py --output build --mode release --jobs 4
  --emit-env powershell`: PASS, оба приложения собраны.
- Native-наборы, все 27 файлов `native/tests/*_test.cpp`, `QT_QPA_PLATFORM=offscreen`:
  200 passed, 0 failed, 1 skipped. Пропуск — `FilePanelTests::longPath`:
  в системе выключен `LongPathsEnabled`.
- Qt-интеграция `go test -a -tags integration ./integration/qt`,
  `QT_QPA_PLATFORM=offscreen`: 47 PASS, 23 FAIL, 8 SKIP, 437 с.
  `TestDesktop3270RussianTypeface` — PASS для EditFull, EditWindowed и Browse.
  Те же 20 тестов завершаются с ошибкой и в сборке исходной версии без панелей
  ISPF на этом хосте: исход сохранения не установлен, ошибка открытия файла или
  действия, отказ допуска без измерения памяти, отсутствие событий FollowMissing
  и ExportRecovery. `TestCommandBarUsesSharedActions`,
  `TestCommandBarRejectedAndReadOnly` и `TestResultNavigationOpensUnopenedUTF16File`
  при повторном запуске: PASS.
- Native-наборы и Qt-интеграция на платформе windows: NOT_RUN.
