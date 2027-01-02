# Проверка UniEdit на текущем хосте

Действуют конституция 3.1.0 и [инструкция сборки](../../docs/development.md#сборка-и-запуск).
Платформы продукта: Linux/Windows/macOS. Обязательна проверка на текущем хосте;
кросс-компиляция и контракты не объявляются нативным запуском другой ОС.

```sh
python3 scripts/build.py --output build --mode release --jobs 2 --emit-env sh
. build/env.sh
python3 scripts/check.py --build build
python3 scripts/make-fixtures.py --output build/fixtures/acceptance --profile acceptance
python3 scripts/check-fixtures.py --input build/fixtures/acceptance
go test -a -tags integration -c -o build/bin/acceptance-qt.test ./integration/qt
python3 scripts/scenarios/resilience.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/performance.py --build build --fixtures build/fixtures/acceptance --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/offline_security.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/package.py --build build --output build/packages/uniedit
build/packages/uniedit/uniedit --check-runtime
```

При уже проверенной сборке `check.py --skip-build` всё равно требует полный
`build/reports/build.json`. Запуск с `--only` даёт статус `PARTIAL`. Во время
полной проверки сборки не меняйте исходники. Перед измерениями завершите
параллельные сборки и проверки с санитайзерами. Контрольные данные синтетические.
В наборе `acceptance` есть файлы больше оперативной памяти, поэтому нужны SSD
и не менее 64 ГиБ свободного места. Логи и исходные замеры хранятся в
`build/reports`. В отчётах указано, использовался ли прогретый кэш. Для проверки
работы без сети в Linux нужен доступ `ptrace` к собственным дочерним процессам.

Видимое окно на текущем хосте проверяется отдельно:

```sh
python3 scripts/scenarios/linux.py --build build --package build/packages/uniedit --binary build/bin/acceptance-qt.test
```

Проверьте открытие через меню, аргументы запуска и перетаскивание, два
последовательных сохранения, буфер обмена, отмену и повтор, ввод через IME при
открытом диалоге, восстановление несохранённых правок и остановку рабочих
процессов. Тестовые события Qt проверяют обработку событий в приложении.
Физическая клавиатура и системный IME требуют отдельной проверки. Нативные
проверки Windows и macOS могут иметь статус `NOT_RUN`.

Первый экран просмотра должен появиться не позднее чем через 2 с, суммарный
RSS процессов не должен превышать 512 МиБ. Буквальный поиск `ERROR` по 1 ГиБ
должен вернуть весь миллион строк за 30 с. Проверьте не менее 100 замеров
отклика интерфейса. 95-й процентиль — до 100 мс, максимальная блокировка — до
1 с. Предел времени реакции на отмену и дописывание при слежении — 1 с.
Для индекса проведите не менее пяти пар A/B. При замедлении по медиане свыше 5%
фоновое индексирование отключается. При ошибке, задержке или нехватке ресурсов
подсветки во всех трёх режимах сохраняются текст и история. Редактирование
и сохранение большого файла измеряются полностью, включая участки после 64 МиБ.

Проверка восстановления моделирует неполную запись, исчерпание места, ошибки
синхронизации и закрытия файлов, неизвестные схемы и аварийное завершение во
время обновления или отката представления. Проверки Btrfs выполняются на этой
файловой системе. Для NTFS, ext4 и APFS проверяются общие контракты. Результаты
старого механизма сохранения приведены в [историческом отчёте](../../docs/validation/resilience.md).
[Текущая запись файлов](../../docs/storage/windows-save.md).

Пользовательская приёмка SC-001 пока NOT_RUN: участников нет. Протокол готов в
[usability.md](../../docs/validation/usability.md).
[Восстановление сеанса](../../docs/operations.md#восстановление-сеанса) и
[очистка и откат](../../docs/development.md#очистка-и-откат).
Фактическая матрица: [P1](../../docs/validation/p1.md), [P2](../../docs/validation/p2.md).
