# Локальное расширение Golua v0.4.0

Исходный проект — [Golua](https://github.com/arnodel/golua), тег `v0.4.0`,
коммит `5b21d4825358c250d555ccc52925a071192983a5`, лицензия Apache-2.0.
Контрольная сумма модуля — `h1:60EzHcDzfhuOcyRo+G0tblJIt/6qekKcP1jJOyAJojA=`.
Исходники получены через `go mod download` с проверкой в `sum.golang.org`.

Изменены `runtime/uniedit_timeslice.go`, `runtime/uniedit_timeslice_noquotas.go`,
`lib/stringlib/matching.go`, `runtime/thread.go` и этот документ.
`ResetTimeSlice` сбрасывает счётчики времени и вычислительных шагов перед
возобновлением сопрограммы. Порог следующей проверки времени также
пересчитывается. Контекст памяти и флаги сохраняются. Если между приостановкой
и возобновлением вызвать обычный `CallContext`, `GoCont` освобождает память
в другом контексте и вызывает панику `Too much mem released`. Воспроизведение
есть в `TestRunStreamingAndSandbox` пакета `internal/scripting`.

Метод доступен приложению между синхронными вызовами `Resume`. Скрипты Lua его
не видят. Учёт памяти, вычислительных шагов и проверка ограничений сохраняются.
Общий предел выделений Lua — 32 МиБ, предел одного вычислительного участка —
8 000 000 шагов. В сборке с тегом `noquotas` метод пуст, и UniEdit отказывает
в запуске Lua.

Исправлен случай в `gsub`: после удаления всех символов `sb.Len()==0`
приводило к возврату исходной строки. Условие оптимизации теперь также
требует `sj==0`, то есть отсутствие обработанных байтов. Прежнее поведение
мешало декодеру Base64 пропускать порцию, целиком состоящую из пробельных
символов. Проверки — `TestBase64EveryBoundary` и `TestRunGsub`.
SHA-256 исходного `lib/stringlib/matching.go`:
`5d25cbd67f38303721bac91492e4f9d713b369cc2f434c47e0b6eafb193c53d7`.

В `runtime/thread.go` освобождение памяти стека горутины через `ReleaseBytes`
перенесено до заключительного вызова `sendResumeValues`. После отправки
получатель может закрыть `Runtime`. Прежний порядок допускал гонку с `PopContext`.
SHA-256 исходного `runtime/thread.go`:
`7fab468fb0b88ce739219a5826d5309bb95ac442c5841bedcafd9a2ce09e0ff6`.

Проверки из корня репозитория:

```sh
go test github.com/arnodel/golua/runtime
go test -race ./internal/scripting
go test -race ./internal/scripting ./internal/app -run 'Test(Run|Host|Builtin|Base64|Lua)'
```

Отдельный тест подтверждает, что ожидание ввода-вывода может длиться дольше
вычислительного участка, а его завершение не сбрасывает расход памяти Lua.
