package platform

import "encoding/binary"

// WindowsReplaceResult описывает именно выполненный Win32 вызов. Ошибка
// транспорта не подменяет его физический исход, а отсутствие ответа не является
// доказательством сохранности всех имён. Эти правила тестируются на текущем хосте.
type WindowsReplaceResult struct {
	Attempted, Returned, Succeeded, BackupSpecified bool
	Code                                            uint32
}

const (
	windowsUnableRemoveReplaced   uint32 = 1175
	windowsUnableMoveReplacement  uint32 = 1176
	windowsUnableMoveReplacement2 uint32 = 1177
)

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

// FILE_STREAM_INFO: два DWORD, два LARGE_INTEGER и UTF-16 имя. Profile допускает
// только unnamed data stream; иные metadata явно требуют Save As, не отбрасываются.
func windowsSingleDataStream(data []byte, size uint64) error {
	if len(data) < 38 || binary.LittleEndian.Uint32(data[:4]) != 0 || binary.LittleEndian.Uint32(data[4:8]) != 14 {
		return ErrSaveAsRequired
	}
	if binary.LittleEndian.Uint64(data[8:16]) != size {
		return ErrSaveConflict
	}
	for i, value := range []uint16{':', ':', '$', 'D', 'A', 'T', 'A'} {
		if binary.LittleEndian.Uint16(data[24+2*i:26+2*i]) != value {
			return ErrSaveAsRequired
		}
	}
	return nil
}
