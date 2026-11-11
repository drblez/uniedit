//go:build race

package app

// replaceAllAllocationBudget ограничивает суммарные Go-выделения тестовой замены
// 4 МиБ под race: измерено около 92 МиБ, порог 128 МиБ оставляет запас инструментированной сборке.
// Это порог регрессионного теста, а не лимит памяти приложения.
const replaceAllAllocationBudget = 128 << 20
