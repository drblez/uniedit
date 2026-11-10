# Автономность и конфиденциальность

`build/reports/offline-security.json`: PASS. Проверены privacy integration и
реальные Qt/worker сценарии открытия, поиска по буферам/диску, JSON/XML,
дерева/XPath и dirty recovery. Fixtures синтетические.

```sh
. build/env.sh
python3 scripts/scenarios/offline_security.py --build build --binary build/bin/acceptance-qt.test
```

`scripts/native/offline_exec.c` ставит наследуемый seccomp на собственный child:
IPv4/IPv6 sockets отвергаются EPERM, AF_UNIX остаётся для IPC/Qt.
Отдельный probe проверяет оба запрета и рабочий Unix socket. Ptrace наблюдает
только собственных потомков; kernel останавливает лишь open/exec/socket/connect/
bind, а не каждый read/write. Трасса хранит метаданные путей/семейств/родства
PID и выхода; payload документов, IPC и переменные окружения не записываются.
Любой посторонний executable, внешний socket или неполная трасса даёт FAIL.

В default sandbox ptrace был запрещён; фактический trace-прогон выполнен с
разрешением трассировки собственных процессов. Первая трасса всех syscalls
искажала сроки измерения RAM. Фильтрация в kernel устранила это влияние;
критерий свежести снимка памяти и продуктовые deadlines не менялись.
XXE worker не открыл sentinel; XML обработка отвергла DTD без вывода данных.

`integration/privacy_test.go` проверяет production Guard→safe diagnostics→JSONL,
отсутствие синтетического секрета/поисковой строки/чувствительного пути в журнале,
неизменность sentinel и приватные права fixture state. Исходная причина ошибки
сохраняется для errors.Is/As, а не сериализуется через Error().

Поиск в собственных исходниках не обнаружил dlopen/QLibrary/QPluginLoader.
Единственный product exec находится в `internal/worker/process.go` и запускает
явно заданный собственный helper с `--role`, без shell. Qt platform/input/image
plugins необходимы динамическому Qt и входят в проверенную поставку; это не
механизм пользовательских исполняемых расширений UniEdit. Lexilla/Scintilla
статически собраны, файлы и команды редактора не исполняются как команды ОС.

Проверка относится к Linux seccomp/ptrace и проверенным путям выполнения.
Она не объявляет нативный offline запуск Windows/macOS пройденным и не заменяет
аудит нового кода при добавлении функций.
