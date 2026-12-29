# Локальная поправка XPath 1.0

Исходный проект — [antchfx/xpath](https://github.com/antchfx/xpath), версия
`v1.3.9`, коммит `b3db067dea99596bc51ca5daf4751ba2e67c44d0`.
Контрольная сумма модуля — `h1:muXJSod6jRzhsiUjvduNSxsRSptFZ2GOJ1oMD1QkPSA=`.
Лицензия MIT сохранена в `LICENSE`. Исходники взяты из проверенного кэша модулей Go.

Изменение в `build.go`, функция `axisPredicate`: если узел реализует
`NamespaceURL`, сравниваются развёрнутые имена. В выражении `p:*` пустое
`LocalName` означает любое локальное имя. Для квалифицированного имени без
префикса пространство имён XPath 1.0 пустое. Исходные префиксы и результат
`name()` сохраняются. UniEdit разрешает только функции из своего списка.

Проверка — `TestXPathExpandedNamesAreExact` в `internal/structured` и тесты
исходного модуля. Версию `v1.3.9` закрепляет директива `require` в `go.mod`,
а `replace` указывает на эти исходники.
