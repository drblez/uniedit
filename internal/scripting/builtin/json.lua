--- Встроенные JSON/JSONL-команды; числа сохраняют прежние ID меню и профилей.
local commands = {
    [37] = {"json", "validate"}, [38] = {"json", "format"},
    [39] = {"json", "keys"}, [40] = {"json", "values"},
    [41] = {"jsonl", "validate"}, [42] = {"jsonl", "format"},
    [43] = {"json", "fold"}, [52] = {"json", "tree"},
}
local command = assert(commands[action], "unknown JSON command")
editor.structured(command[1], command[2])
