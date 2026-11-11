package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// ErrProfile означает неизвестную схему, повреждение или неподдерживаемую настройку.
var ErrProfile = errors.New("настройки профиля требуют проверки")

// Profile содержит только UI-настройки, без текста документов, образцов поиска и history.
type Profile struct {
	// Schema фиксирует версию формата: 1 — без Dialogs, 2 — с Dialogs.
	// Name — Classic либо ISPF Enhanced.
	Schema uint32 `json:"schema"`
	Name   string `json:"name"`
	// Panels задаёт показ панелей и расположение результатов.
	Panels ProfilePanels `json:"panels"`
	// Shortcuts переопределяет action ID→Qt PortableText, пустая строка отключает key.
	Shortcuts map[uint64]string `json:"shortcuts"`
	// ConflictPolicy: reject сохраняет прежнюю конфигурацию целиком.
	ConflictPolicy string `json:"conflict_policy"`
	// Dialogs хранит запомненные значения панелей: «панель → {поле → значение}»;
	// значения — флажки, числа и строки (каталог поиска, маска файлов).
	Dialogs map[string]map[string]any `json:"dialogs,omitempty"`
}

// ProfilePanels хранит только видимость и положение dock, не данные панелей.
type ProfilePanels struct {
	// Commands/Lines включают командное поле и gutter; Results — dock результатов.
	Commands bool `json:"commands"`
	Lines    bool `json:"lines"`
	Results  bool `json:"results"`
	// Dock: bottom/right/left. Сами результаты сохраняются при любом расположении.
	Dock string `json:"dock"`
}

// DefaultProfile возвращает независимые настройки имени name и пустые overrides.
// Неизвестное name сохраняется для последующего явного Validate, не исправляется.
func DefaultProfile(name string) Profile {
	return Profile{Schema: 2, Name: name, Panels: ProfilePanels{Commands: name == "ISPF Enhanced", Lines: name == "ISPF Enhanced", Results: true, Dock: "bottom"}, Shortcuts: map[uint64]string{}, ConflictPolicy: "reject"}
}

// DecodeProfile проверяет schema/JSON без применения настроек.
// data — заимствованные bytes; результат владеет картой. Возвращает ErrProfile
// при неизвестных полях/схеме; конфликт keys проверяет app/native текущей платформы.
// Записи схемы 1 читаются без изменений; Dialogs допустимы только в схеме 2.
func DecodeProfile(data []byte) (Profile, error) {
	var p Profile
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if len(data) > 64<<10 || d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || (p.Schema != 1 && p.Schema != 2) || (p.Name != "Classic" && p.Name != "ISPF Enhanced") || p.ConflictPolicy != "reject" || len(p.Shortcuts) > 64 {
		return Profile{}, ErrProfile
	}
	if p.Panels.Dock != "bottom" && p.Panels.Dock != "left" && p.Panels.Dock != "right" {
		return Profile{}, ErrProfile
	}
	if p.Schema == 1 && p.Dialogs != nil || !validDialogs(p.Dialogs) {
		return Profile{}, ErrProfile
	}
	return p, nil
}

// validDialogs ограничивает запомненные значения панелей теми же пределами, что
// и native: до 64 панелей и 64 полей, значения — bool, число или строка до 4096 символов.
func validDialogs(dialogs map[string]map[string]any) bool {
	if len(dialogs) > 64 {
		return false
	}
	for panel, fields := range dialogs {
		if panel == "" || len(fields) > 64 {
			return false
		}
		for field, value := range fields {
			if field == "" {
				return false
			}
			switch v := value.(type) {
			case bool, float64:
			case string:
				if len([]rune(v)) > 4096 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// ProfileJournal владеет только append cursor настроек; backend принадлежит State.
// Ошибка Write/Sync или спорный хвост запрещают новые записи без обследования.
type ProfileJournal struct {
	file   document.PageBackend
	offset uint64
	failed bool
}

// OpenProfileJournal читает CRC-защищённые schema 1 frames и последнюю настройку.
// ctx ограничивает State I/O, file — заимствованный private ManifestObject.
// Возвращает journal/последний профиль/ошибку; неполный хвост не перезаписывается.
func OpenProfileJournal(ctx context.Context, file document.PageBackend) (*ProfileJournal, Profile, error) {
	j := &ProfileJournal{file: file}
	p := DefaultProfile("Classic")
	if ctx == nil || file == nil {
		return nil, p, ErrProfile
	}
	size, err := file.Size(ctx)
	if err != nil {
		return nil, p, err
	}
	if size > math.MaxInt64 {
		return nil, p, ErrProfile
	}
	for j.offset < size {
		var h [16]byte
		if size-j.offset < 16 {
			j.failed = true
			return j, p, ErrProfile
		}
		n, e := file.ReadAt(ctx, h[:], int64(j.offset))
		if e != nil || n != 16 {
			j.failed = true
			return j, p, errors.Join(ErrProfile, e)
		}
		length := uint64(binary.LittleEndian.Uint32(h[8:12]))
		if string(h[:4]) != "UPR1" || binary.LittleEndian.Uint32(h[4:8]) != 1 || length == 0 || length > 64<<10 || length > size-j.offset-16 {
			j.failed = true
			return j, p, ErrProfile
		}
		body := make([]byte, int(length))
		n, e = file.ReadAt(ctx, body, int64(j.offset+16))
		if e != nil || uint64(n) != length || crc32.ChecksumIEEE(body) != binary.LittleEndian.Uint32(h[12:]) {
			j.failed = true
			return j, p, errors.Join(ErrProfile, e)
		}
		next, e := DecodeProfile(body)
		if e != nil {
			j.failed = true
			return j, p, e
		}
		p = next
		j.offset += 16 + length
	}
	return j, p, nil
}

// Append публикует p только после Write/Sync; caller проверяет конфликты до вызова.
// ctx — срок I/O, p копируется сериализацией. Ошибка сохраняет предыдущую настройку
// авторитетной и запрещает повторную запись неизвестного хвоста данным journal.
func (j *ProfileJournal) Append(ctx context.Context, p Profile) error {
	if j == nil || j.failed {
		return ErrProfile
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = DecodeProfile(body); err != nil {
		return err
	}
	if j.offset > math.MaxInt64-uint64(16+len(body)) {
		return ErrProfile
	}
	data := make([]byte, 16, 16+len(body))
	copy(data, "UPR1")
	binary.LittleEndian.PutUint32(data[4:], 1)
	binary.LittleEndian.PutUint32(data[8:], uint32(len(body)))
	binary.LittleEndian.PutUint32(data[12:], crc32.ChecksumIEEE(body))
	data = append(data, body...)
	n, err := j.file.WriteAt(ctx, data, int64(j.offset))
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = j.file.Sync(ctx)
	}
	if err != nil {
		j.failed = true
		return err
	}
	j.offset += uint64(len(data))
	return nil
}
