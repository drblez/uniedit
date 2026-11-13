--- Потоковая порция RFC 4648. Host передаёт data, carry, final, url, decode, ended.
--- Возвращает {output, carry, ended}; состояние не содержит весь документ.
---@return table Результат порции; неверный алфавит/padding вызывает ошибку до Commit.
local alphabet = url and "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
                     or "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
local out = {}
local input = carry .. data
if not decode then
    local finish = #input - (#input % 3)
    for i = 1, finish, 3 do
        local a, b, c = input:byte(i, i + 2)
        -- Три октета разбиваются на четыре шестибитных индекса без float.
        local n = (a << 16) | (b << 8) | c
        out[#out + 1] = alphabet:sub(((n >> 18) & 63) + 1, ((n >> 18) & 63) + 1)
                    .. alphabet:sub(((n >> 12) & 63) + 1, ((n >> 12) & 63) + 1)
                    .. alphabet:sub(((n >> 6) & 63) + 1, ((n >> 6) & 63) + 1)
                    .. alphabet:sub((n & 63) + 1, (n & 63) + 1)
    end
    carry = input:sub(finish + 1)
    if final and #carry > 0 then
        local a, b = carry:byte(1, 2)
        b = b or 0
        out[#out + 1] = alphabet:sub((a >> 2) + 1, (a >> 2) + 1)
                    .. alphabet:sub((((a & 3) << 4) | (b >> 4)) + 1, (((a & 3) << 4) | (b >> 4)) + 1)
                    .. (#carry == 2 and alphabet:sub(((b & 15) << 2) + 1, ((b & 15) << 2) + 1) or "=") .. "="
        carry = ""
    end
else
    -- Только ASCII whitespace допустим между символами; прочие байты не теряются молча.
    input = input:gsub("[ \t\r\n\v\f]", "")
    if ended and #input > 0 then error("data after padding") end
    local values = {}
    for i = 1, #alphabet do values[alphabet:byte(i)] = i - 1 end
    local finish = #input - (#input % 4)
    for i = 1, finish, 4 do
        local a, b, c, d = input:byte(i, i + 3)
        local va, vb, vc, vd = values[a], values[b], values[c], values[d]
        if ended or va == nil or vb == nil then error("invalid alphabet") end
        if c == 61 then
            -- При двух '=' младшие четыре бита второго индекса обязаны быть нулём.
            if d ~= 61 or (vb & 15) ~= 0 then error("invalid padding") end
            out[#out + 1] = string.char((va << 2) | (vb >> 4))
            ended = true
        elseif vc ~= nil and d == 61 then
            if (vc & 3) ~= 0 then error("invalid padding bits") end
            out[#out + 1] = string.char((va << 2) | (vb >> 4), ((vb & 15) << 4) | (vc >> 2))
            ended = true
        elseif vc ~= nil and vd ~= nil then
            out[#out + 1] = string.char((va << 2) | (vb >> 4), ((vb & 15) << 4) | (vc >> 2), ((vc & 3) << 6) | vd)
        else error("invalid alphabet") end
    end
    carry = input:sub(finish + 1)
    if final and #carry > 0 then
        -- MIME Tools и распространённые Base64 источники допускают хвост без padding.
        -- Оба алфавита принимают его только при нулевых неиспользуемых битах.
        if ended or #carry == 1 then error("missing padding") end
        local a, b, c = carry:byte(1, 3)
        local va, vb, vc = values[a], values[b], values[c]
        if va == nil or vb == nil then error("invalid alphabet") end
        if #carry == 2 then
            if (vb & 15) ~= 0 then error("invalid padding bits") end
            out[#out + 1] = string.char((va << 2) | (vb >> 4))
        else
            if vc == nil or (vc & 3) ~= 0 then error("invalid padding bits") end
            out[#out + 1] = string.char((va << 2) | (vb >> 4), ((vb & 15) << 4) | (vc >> 2))
        end
        carry = ""
    end
end
return {table.concat(out), carry, ended or false}
