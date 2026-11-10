package platform

// WindowsReplaceResult описывает именно выполненный Win32 вызов. Ошибка
// транспорта не подменяет его физический исход, а отсутствие ответа не является
// доказательством сохранности всех имён. Эти правила тестируются на текущем хосте.
type WindowsReplaceResult struct {
	Attempted, Returned, Succeeded, BackupSpecified bool
	Code                                            uint32
}

// Коды ReplaceFileW: 1175 — не удалён прежний файл, 1176 — не перемещён
// replacement, 1177 — частичный исход второго перемещения. При 1176 наличие
// backup меняет доказуемый исход; потерянный ответ всегда рассматривается отдельно.
const (
	windowsUnableRemoveReplaced   uint32 = 1175
	windowsUnableMoveReplacement  uint32 = 1176
	windowsUnableMoveReplacement2 uint32 = 1177
)

// Publication классифицирует r по фактической попытке/ответу Win32.
// Возвращает NotPublished только при доказанном отказе до публикации,
// Published при явном успехе, Unknown для потери ответа/противоречий/частичного
// исхода; транспортная ошибка не подменяет эти evidence.
func (r WindowsReplaceResult) Publication() SavePublication {
	if !r.Attempted {
		if r.Succeeded || r.Returned || r.Code != 0 {
			return SavePublicationUnknown
		}
		return SaveNotPublished
	}
	if !r.Returned {
		return SavePublicationUnknown
	}
	if r.Succeeded {
		if r.Code != 0 {
			return SavePublicationUnknown
		}
		return SavePublished
	}
	if r.Code == 0 {
		return SavePublicationUnknown
	}
	switch r.Code {
	case windowsUnableRemoveReplaced:
		return SaveNotPublished
	case windowsUnableMoveReplacement2:
		return SavePublicationUnknown
	case windowsUnableMoveReplacement:
		if !r.BackupSpecified {
			return SavePublicationUnknown
		}
	}
	return SaveNotPublished
}
