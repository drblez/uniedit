package highlight

import (
	"crypto/sha256"
	"encoding/json"
	"sort"
)

// Language выбирает встроенный JSON/XML lexer, простой Log либо нейтральный Plain.
type Language string

// JSON/XML используют закреплённую LexillaVersion=5.5.5; Log имеет
// встроенную конфигурацию log версии 1, Plain — none версии 1 без окраски.
const (
	JSON           Language = "JSON"
	XML            Language = "XML"
	Log            Language = "Log"
	Plain          Language = "Plain"
	LexillaVersion          = "5.5.5"
)

// Property содержит compile-time Name/Value одного разрешённого свойства lexer.
type Property struct{ Name, Value string }

// Configuration связывает Language с Lexer/Version, закрытыми Properties
// и WordLists. Возвращаемые slices принадлежат caller, hashes входят в LexKey.
type Configuration struct {
	Language       Language
	Lexer, Version string
	Properties     []Property
	WordLists      []string
}

// ConfigurationFor принимает language JSON/XML/Log/Plain и возвращает owned
// Configuration с закрытым Lexer/Version, сортированными Properties и WordLists
// либо ErrInvalid. Данные compile-time, внешние пути/расширения не загружаются.
func ConfigurationFor(language Language) (Configuration, error) {
	c := Configuration{Language: language, Version: LexillaVersion}
	switch language {
	case JSON:
		c.Lexer = "json"
		c.Properties = []Property{{"fold", "1"}, {"fold.compact", "0"}, {"lexer.json.allow.comments", "0"}, {"lexer.json.escape.sequence", "1"}}
		c.WordLists = []string{"false null true", "@base @context @container @graph @id @index @language @list @nest @none @prefix @propagate @protected @reverse @set @type @value @version @vocab"}
	case XML:
		c.Lexer = "xml"
		c.Properties = []Property{
			{"fold", "1"}, {"fold.html", "1"}, {"fold.compact", "1"}, {"fold.hypertext.comment", "1"}, {"fold.xml.at.tag.open", "1"}, {"html.tags.case.sensitive", "1"},
			{"lexer.xml.allow.scripts", "0"}, {"lexer.xml.allow.php", "0"}, {"lexer.xml.allow.asp", "0"},
			{"lexer.html.allow.php", "0"}, {"lexer.html.allow.asp", "0"}, {"lexer.html.mako", "0"}, {"lexer.html.django", "0"},
		}
		c.WordLists = []string{"", "", "", "", "", ""}
	case Log:
		c.Lexer = "log"
		c.Version = "1"
	case Plain:
		c.Lexer = "none"
		c.Version = "1"
	default:
		return Configuration{}, ErrInvalid
	}
	sort.Slice(c.Properties, func(i, j int) bool { return c.Properties[i].Name < c.Properties[j].Name })
	return c, nil
}

// hashes считает SHA-256 канонического JSON properties/wordlists закрытой конфигурации.
func (c Configuration) hashes() ([32]byte, [32]byte) {
	properties, _ := json.Marshal(c.Properties)
	words, _ := json.Marshal(c.WordLists)
	return sha256.Sum256(properties), sha256.Sum256(words)
}

// Role — общий semantic слой JSON/XML/log, независимый от theme/native style IDs.
type Role uint8

// PlainText нейтрален; Keyword/String/Number/Comment/Operator/Tag/Attribute
// задают синтаксис; ErrorRole/WarningRole/InfoRole/DebugRole — сообщения log.
// roleCount отделяет допустимые роли от неверных значений, не является стилем.
const (
	PlainText Role = iota
	Keyword
	String
	Number
	Comment
	Operator
	Tag
	Attribute
	ErrorRole
	WarningRole
	InfoRole
	DebugRole
	roleCount
)

// Valid сообщает, входит ли r в закрытый набор ролей 0..roleCount-1.
// Проверка не применяет тему и не изменяет text/selection слои.
func (r Role) Valid() bool { return r < roleCount }

// Номера взяты из закреплённого SciLexer.h 5.5.5. Неизвестные стили нейтральны.
// Роли selection/search здесь отсутствуют: это отдельные слои отображения.
// RoleOf принимает language и style числового закреплённого Lexilla/log lexer.
// Возвращает семантическую Role либо нейтральный PlainText при неизвестном
// значении; текст не меняется, selection/search overlays сюда не входят.
func RoleOf(language Language, style uint8) Role {
	switch language {
	case JSON:
		switch style {
		case 1:
			return Number
		case 2, 9, 10:
			return String
		case 3, 13:
			return ErrorRole
		case 4:
			return Attribute
		case 5, 8:
			return Operator
		case 6, 7:
			return Comment
		case 11, 12:
			return Keyword
		}
	case XML:
		switch style {
		case 1, 2, 11:
			return Tag
		case 3, 4, 23:
			return Attribute
		case 5:
			return Number
		case 6, 7, 17, 19, 24, 25:
			return String
		case 8, 10, 12, 13, 18, 27, 28:
			return Operator
		case 9, 20, 29, 30:
			return Comment
		case 22:
			return Keyword
		case 26:
			return ErrorRole
		}
	case Log:
		switch style {
		case 1:
			return ErrorRole
		case 2:
			return WarningRole
		case 3:
			return InfoRole
		case 4:
			return DebugRole
		}
	}
	return PlainText
}

// Appearance задаёт Foreground native palette цвета и Bold/Italic/Underline
// признаки шрифта. Изменение оформления не переписывает semantic styles/root.
type Appearance struct {
	Foreground              uint32
	Bold, Italic, Underline bool
}

// Theme содержит непустой ID, ненулевую Version и фиксированный roles массив
// Appearance. Тема не входит в LexKey и не требует нового исходного Lex/Fold.
type Theme struct {
	ID      string
	Version uint64
	roles   [roleCount]Appearance
}

// DefaultTheme возвращает независимую greenscreen тему uniedit-3270-green
// версии 1. Расширенные цвета 3270 различают semantic роли на тёмном экране;
// ошибки дополнительно подчёркнуты. I/O и повторный Lex не выполняются.
func DefaultTheme() Theme {
	return Theme{ID: "uniedit-3270-green", Version: 1, roles: [roleCount]Appearance{
		PlainText: {Foreground: 0x66ff66}, Keyword: {Foreground: 0x78dce8, Bold: true}, String: {Foreground: 0xb494e8}, Number: {Foreground: 0xf0d879},
		Comment: {Foreground: 0x5c9670}, Operator: {Foreground: 0xd4edda}, Tag: {Foreground: 0x74c7ec}, Attribute: {Foreground: 0x9faae8},
		ErrorRole: {Foreground: 0xff6b68, Bold: true, Underline: true}, WarningRole: {Foreground: 0xffd966, Underline: true}, InfoRole: {Foreground: 0x69e2bf}, DebugRole: {Foreground: 0x668790},
	}}
}

// Appearance принимает проверяемую role и возвращает её value и true
// для темы с ненулевой ID/Version; неверные поля дают zero,false.
// Возвращается копия без права менять theme.roles и без перечитывания styles.
func (t Theme) Appearance(role Role) (Appearance, bool) {
	if t.ID == "" || t.Version == 0 || !role.Valid() {
		return Appearance{}, false
	}
	return t.roles[role], true
}
