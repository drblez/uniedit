# Локальное расширение Golua v0.4.0

Upstream: https://github.com/arnodel/golua, tag v0.4.0,
commit 5b21d4825358c250d555ccc52925a071192983a5, Apache-2.0.
Module checksum: h1:60EzHcDzfhuOcyRo+G0tblJIt/6qekKcP1jJOyAJojA=.
Исходники получены через go mod download с проверкой sum.golang.org.

Изменения: runtime/uniedit_timeslice{,_noquotas}.go, lib/stringlib/matching.go, runtime/thread.go и этот файл.
ResetTimeSlice сбрасывает elapsed time перед resume, не создавая новый контекст
памяти. Обычный CallContext между yield/resume недопустим: GoCont освобождает
память в другом контексте и вызывает panic «Too much mem released».
Воспроизведение — internal/scripting TestRunStreamingAndSandbox.
Никаких отключений memory/compliance/CPU учёта нет. Метод вызывается только host
между синхронными Resume, из Lua недоступен; root quota 32 МиБ сохраняется.
В noquotas build метод пуст, а UniEdit явно отказывает в запуске.

Проверка: go test github.com/arnodel/golua/runtime и
 go test -race ./internal/scripting; отдельный тест проверяет задержку host I/O
дольше вычислительного участка и сохранение memory quota между resume.

Дополнительный подтверждённый дефект gsub: при удалении всей строки sb.Len()==0
возвращал исходник, хотя замены уже состоялись. Условие оптимизации дополнено
sj==0 (ни одного потреблённого байта). Иначе Base64 decoder не мог убрать порцию,
состоящую только из whitespace. Проверки: TestBase64EveryBoundary и TestRunGsub.
Исходный SHA-256 lib/stringlib/matching.go: 5d25cbd67f38303721bac91492e4f9d713b369cc2f434c47e0b6eafb193c53d7.

Для ограничения стоимости встроенного Lua pattern engine вычислительный участок
имеет также 8 000 000 CPU ticks. ResetTimeSlice сбрасывает CPU counter участка,
elapsed time и порог следующей проверки времени; память и флаги не меняются.

Race исправление runtime/thread.go: ReleaseBytes goroutine stack выполняется до
terminal sendResumeValues, а не после. Получатель уже после send вправе закрыть
Runtime; прежний порядок гонялся с PopContext. Проверка: go test -race
./internal/scripting ./internal/app -run 'Test(Run|Host|Builtin|Base64|Lua)'.
Исходный SHA-256 runtime/thread.go: 7fab468fb0b88ce739219a5826d5309bb95ac442c5841bedcafd9a2ce09e0ff6.
