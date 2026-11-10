# Локальная поправка XPath 1.0

Основа: github.com/antchfx/xpath v1.3.9, commit
b3db067dea99596bc51ca5daf4751ba2e67c44d0, модульный SHA-256
h1:muXJSod6jRzhsiUjvduNSxsRSptFZ2GOJ1oMD1QkPSA=.
Лицензия MIT сохранена в LICENSE. Исходники взяты из проверенного Go module cache.

Единственное изменение в build.go / axisPredicate: при реализации NamespaceURL
сопоставляются expanded names. Для p:* LocalName может быть пустым wildcard,
для unprefixed QName пространство имён XPath 1.0 пустое. Исходные prefix и name()
не меняются. Доступные функции по-прежнему ограничиваются allowlist UniEdit.

Проверки: internal/structured/TestXPathExpandedNamesAreExact, upstream module tests.
Go require закрепляет v1.3.9; replace указывает на эти проверяемые исходники.
