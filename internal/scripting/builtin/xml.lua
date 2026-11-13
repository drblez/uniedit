--- Встроенные XML-команды используют потоковый API без внешних сущностей.
local commands = {
    [45] = "validate", [46] = "format", [47] = "text",
    [48] = "attributes", [49] = "fold", [53] = "tree", [55] = "xpath",
}
editor.structured("xml", assert(commands[action], "unknown XML command"))
