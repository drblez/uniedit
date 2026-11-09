package source

import "git.drblez.ru/drblez/uniedit/internal/document"

// InsertionEOL нормализует только новый ввод; существующие base/add ranges
// не затрагиваются. Ending задаёт выбранный пользователем LF/CRLF/CR.
// Незавершённый CR удерживается до следующей порции или явного final.
type InsertionEOL struct {
	// Ending — окончание каждой вставленной строки, не формат исходного файла.
	Ending document.EOL
	// pendingCR отличает CRLF на границе порций от двух отдельных окончаний.
	pendingCR bool
	// failed запрещает продолжать поток после неполного вывода.
	failed bool
}

// Feed передаёт нормализованный UTF-8 в emit. data заимствуется до возврата и
// может разрывать UTF-8 символ: последующий codec обязан проверить его целиком.
// final завершает поток и выводит отложенный CR. emit заимствует порцию до возврата;
// его ошибка возвращается без повторного вывода. Недопустимый Ending даёт ErrInvalid.
func (n *InsertionEOL) Feed(data []byte, final bool, emit func([]byte) error) (failure error) {
	if n == nil || n.failed || emit == nil {
		return document.ErrInvalid
	}
	var ending []byte
	switch n.Ending {
	case document.LF:
		ending = []byte{'\n'}
	case document.CRLF:
		ending = []byte{'\r', '\n'}
	case document.CR:
		ending = []byte{'\r'}
	default:
		return document.ErrInvalid
	}
	defer func() {
		if failure != nil {
			n.failed = true
		}
	}()
	// start отмечает непрерывный участок без EOL; UTF-8 continuation bytes не
	// могут совпасть с ASCII CR/LF, поэтому границы символов здесь не угадываются.
	start := 0
	for index, value := range data {
		if n.pendingCR {
			if err := emit(ending); err != nil {
				return err
			}
			n.pendingCR = false
			if value == '\n' {
				start = index + 1
				continue
			}
		}
		if value != '\r' && value != '\n' {
			continue
		}
		if start < index {
			if err := emit(data[start:index]); err != nil {
				return err
			}
		}
		start = index + 1
		if value == '\r' {
			n.pendingCR = true
		} else if err := emit(ending); err != nil {
			return err
		}
	}
	if start < len(data) {
		if err := emit(data[start:]); err != nil {
			return err
		}
	}
	if final && n.pendingCR {
		if err := emit(ending); err != nil {
			return err
		}
		n.pendingCR = false
	}
	return nil
}
