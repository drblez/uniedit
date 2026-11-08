package highlight

import (
	"crypto/sha256"
	"encoding/json"
	"sort"
)

type Language string

const (
	JSON           Language = "JSON"
	XML            Language = "XML"
	Log            Language = "Log"
	Plain          Language = "Plain"
	LexillaVersion          = "5.5.5"
)

type Property struct{ Name, Value string }
type Configuration struct {
	Language       Language
	Lexer, Version string
	Properties     []Property
	WordLists      []string
}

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
func (c Configuration) hashes() ([32]byte, [32]byte) {
	properties, _ := json.Marshal(c.Properties)
	words, _ := json.Marshal(c.WordLists)
	return sha256.Sum256(properties), sha256.Sum256(words)
}

type Role uint8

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

func (r Role) Valid() bool { return r < roleCount }

// Номера взяты из закреплённого SciLexer.h 5.5.5. Неизвестные стили нейтральны.
// Роли selection/search здесь отсутствуют: это отдельные слои отображения.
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

type Appearance struct {
	Foreground              uint32
	Bold, Italic, Underline bool
}
type Theme struct {
	ID      string
	Version uint64
	roles   [roleCount]Appearance
}

func DefaultTheme() Theme {
	return Theme{ID: "uniedit-light", Version: 1, roles: [roleCount]Appearance{
		PlainText: {Foreground: 0x202020}, Keyword: {Foreground: 0x7040a0, Bold: true}, String: {Foreground: 0x206020}, Number: {Foreground: 0x006080},
		Comment: {Foreground: 0x606060, Italic: true}, Operator: {Foreground: 0x605000}, Tag: {Foreground: 0x2040a0}, Attribute: {Foreground: 0x804000},
		ErrorRole: {Foreground: 0xa00000, Bold: true}, WarningRole: {Foreground: 0x805000, Bold: true}, InfoRole: {Foreground: 0x205080}, DebugRole: {Foreground: 0x606060},
	}}
}
func (t Theme) Appearance(role Role) (Appearance, bool) {
	if t.ID == "" || t.Version == 0 || !role.Valid() {
		return Appearance{}, false
	}
	return t.roles[role], true
}
