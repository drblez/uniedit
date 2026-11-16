package qt

import (
	"encoding/binary"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

// TabState — metadata единственной Go-модели, не копия текста/истории в Qt.
// Неизвестные line/column показаны как ?, координаты uint64 не проходят через
// JSON/double. Capabilities передаются отдельным request.Arg0.
type TabState struct {
	// Styling остаётся видимым в статусе после других действий пользователя.
	Styling StylingStatus
	// Language — идентификатор выбора подсветки; ноль означает автоматический выбор.
	Language uint8
	// Title — пользовательский заголовок UTF-8 без NUL, не rich text.
	Title string
	// Format — encoding/BOM и EOL только нового ввода.
	Format document.Format
	// Mode — показанная проекция авторитетного root.
	Mode document.Mode
	// Dirty/ReadOnly отражают модель, а не native undo/флаги Scintilla.
	Dirty, ReadOnly bool
	// Line/Column — позиции от единицы; неизвестные имеют Known=false и Value=0.
	Line, Column document.Count
}

// Payload кодирует s в ABI metadata v3: UTF-8 title, uint64 позиции и статус цвета.
// Возвращает owned byte-срез либо Invalid при неверном формате, координатах,
// строке/режиме/статусе; native payload handle этим методом не создаётся.
func (s TabState) Payload() ([]byte, error) {
	if _, err := highlight.LanguageFromID(s.Language); err != nil {
		return nil, &Error{Status: Invalid}
	}
	if s.Styling > StyleUnavailable || s.Format.Validate() != nil || !s.Mode.Valid() || s.Line.Validate() != nil || s.Column.Validate() != nil || s.Line.Known && s.Line.Value == 0 || s.Column.Known && s.Column.Value == 0 || s.Mode == document.Browse && !s.ReadOnly || !utf8.ValidString(s.Title) || strings.ContainsRune(s.Title, 0) || len(s.Title) > MaxPayloadBytes-32 {
		return nil, &Error{Status: Invalid}
	}
	data := make([]byte, 32+len(s.Title))
	binary.LittleEndian.PutUint16(data, 3)
	data[6] = byte(s.Styling)
	data[7] = s.Language
	if s.Dirty {
		data[2] |= 1
	}
	if s.ReadOnly {
		data[2] |= 2
	}
	if s.Line.Known {
		data[2] |= 4
	}
	if s.Column.Known {
		data[2] |= 8
	}
	if s.Format.BOM {
		data[2] |= 16
	}
	switch s.Format.Encoding {
	case document.UTF8:
		data[3] = 1
	case document.UTF16LE:
		data[3] = 2
	case document.UTF16BE:
		data[3] = 3
	case document.CP1251:
		data[3] = 4
	case document.CP1252:
		data[3] = 5
	case document.KOI8R:
		data[3] = 6
	case document.CP866:
		data[3] = 7
	}
	switch s.Format.InsertionEOL {
	case document.LF:
		data[4] = 1
	case document.CRLF:
		data[4] = 2
	case document.CR:
		data[4] = 3
	}
	switch s.Mode {
	case document.Browse:
		data[5] = 1
	case document.EditFull:
		data[5] = 2
	case document.EditWindowed:
		data[5] = 3
	}
	binary.LittleEndian.PutUint64(data[8:16], s.Line.Value)
	binary.LittleEndian.PutUint64(data[16:24], s.Column.Value)
	copy(data[32:], s.Title)
	return data, nil
}

// ActionCapability переводит поддержанное действие action в один bit uint64.
// Возвращает маску либо Invalid для неизвестного действия/сдвига за границу.
func ActionCapability(action uint64) (uint64, error) {
	switch action {
	case LanguageAction, HighlightAction, SelectAllAction, UndoAction, RedoAction, SaveAction, NewAction, OpenAction, SaveAsAction, CopyAction, CutAction, PasteAction, FindAction, FindNextAction, ReplaceAction, CloseTabAction:
		return uint64(1) << action, nil
	default:
		return 0, &Error{Status: Invalid}
	}
}

// StylingStatus — сохраняемый в метаданных вкладки исход производной подсветки.
// Он не является состоянием текста, dirty или истории.
type StylingStatus uint8

const (
	// StyleNone — обычный текст без выбранного лексера.
	StyleNone StylingStatus = iota
	// StylePending — подготовка полного проверенного baseline вне GUI.
	StylePending
	// StyleReady — роли текущего root/window полностью применены.
	StyleReady
	// StyleMemory — цвет выключен из-за неподтверждённой памяти.
	StyleMemory
	// StyleSlow — цвет выключен после превышения срока лексера.
	StyleSlow
	// StyleFailure — лексер/формат cache не удалось обработать безопасно.
	StyleFailure
	// StyleStorage — производному кэшу не хватило места или отказал I/O.
	StyleStorage
	// StyleUnavailable — цвет выключен после отмены/недоступности worker.
	StyleUnavailable
)
