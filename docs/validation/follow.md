# Ядро Follow/Tail — T078, T082

`internal/source/follow.go` наблюдает один открытый descriptor и отдельно
проверяемое имя. События Append/Truncated/Replaced/Missing/ReadFailed различаются;
ошибка stat/read не превращается в Missing. При truncate/replace формируется
отдельный Next с новым generation, чтение нового текста запрещено до Bind.

Poll читает не более 64 КиБ raw и отдаёт UTF-8 ограниченными порциями. Codec carry
сохраняется между вызовами: неполный UTF-8 scalar, UTF-16 odd byte/surrogate и CRLF
не теряются и не заменяются. Неполная последняя строка отмечается отдельно.
Stop прекращает дальнейшие чтения и сохраняет число недекодированных bytes для
предупреждения. Decode/emit ошибка не продвигает подтверждённый offset/codec.

Тесты сначала запускались RED без API (`browse-follow-red.log`), затем прошли
с race detector (`browse-follow.log`): оба UTF-16 endian по каждому byte,
разделённый UTF-8/CRLF, generation/rebind, missing/read failure, bounded backlog,
Cancel, emit failure/retry и short read. Отдельного timer/фонового prepass в ядре нет.

Интеграция реального worker, переключатели Follow/автопрокрутки и видимое
обновление Browse относятся к T083; этот отчёт не объявляет их реализованными.
