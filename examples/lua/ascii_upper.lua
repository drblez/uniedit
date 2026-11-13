--- Переводит ASCII буквы выделения/документа в верхний регистр, сохраняет байты/EOL.
while true do
    local chunk = editor.read()
    if chunk == nil then break end
    editor.write(chunk:gsub("[a-z]", function(c) return string.char(c:byte() - 32) end))
end
