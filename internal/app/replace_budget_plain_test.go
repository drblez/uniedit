//go:build !race

package app

// replaceAllAllocationBudget сохраняет исходный порог суммарных Go-выделений
// тестовой замены 4 МиБ без race. Он отделён от инструментированной сборки
// и продолжает обнаруживать прежний рост pending с размером документа.
const replaceAllAllocationBudget = 64 << 20
