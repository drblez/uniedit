--- Команды работают с выделением, а без выделения — со всем документом.
--- Алгоритм base64.lua обрабатывает отдельные порции с переносом хвоста.
local commands = {
    [59] = {false, false}, [60] = {true, false},
    [61] = {false, true}, [62] = {true, true},
}
local command = assert(commands[action], "unknown Base64 command")
editor.base64(command[1], command[2])
