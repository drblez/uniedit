package highlight

import (
	"path/filepath"
	"strings"
)

// Встроенные языки используют закреплённую версию Lexilla.
const (
	CPP        Language = "CPP"
	Go         Language = "Go"
	Python     Language = "Python"
	JavaScript Language = "JavaScript"
	SQL        Language = "SQL"
	Shell      Language = "Shell"
	HTML       Language = "HTML"
	CSS        Language = "CSS"
	YAML       Language = "YAML"
	Markdown   Language = "Markdown"
	INI        Language = "INI"
	Makefile   Language = "Makefile"
	Diff       Language = "Diff"
	Rust       Language = "Rust"
	Java       Language = "Java"
	CSharp     Language = "CSharp"
)

// Порядок идентификаторов сохраняется в сеансе и передаётся меню.
var languageChoices = [...]Language{"", Plain, JSON, XML, CPP, Go, Python, JavaScript, SQL, Shell, HTML, CSS, YAML, Markdown, INI, Makefile, Diff, Rust, Java, CSharp}

// LanguageFromID возвращает язык меню; ноль означает автоматическое определение.
func LanguageFromID(id uint8) (Language, error) {
	if int(id) >= len(languageChoices) {
		return "", ErrInvalid
	}
	return languageChoices[id], nil
}

// ID возвращает устойчивый идентификатор выбора языка.
func (language Language) ID() (uint8, error) {
	for id, item := range languageChoices {
		if item == language {
			return uint8(id), nil
		}
	}
	return 0, ErrInvalid
}

func developmentConfiguration(language Language) (Configuration, error) {
	c := Configuration{Language: language, Version: LexillaVersion, Properties: []Property{{"fold", "1"}}}
	switch language {
	case CPP:
		c.Lexer = "cpp"
		c.WordLists = []string{"alignas alignof asm auto bool break case catch char class const constexpr continue decltype default delete do double else enum explicit export extern false float for friend goto if inline int long namespace new noexcept nullptr operator private protected public register reinterpret_cast return short signed sizeof static static_assert struct switch template this thread_local throw true try typedef typeid typename union unsigned using virtual void volatile wchar_t while"}
	case Go:
		c.Lexer = "cpp"
		c.WordLists = []string{"break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var true false nil bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr"}
		c.Properties = append(c.Properties, Property{"lexer.cpp.backquoted.strings", "1"})
	case Python:
		c.Lexer = "python"
		c.WordLists = []string{"False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield"}
	case JavaScript:
		c.Lexer = "cpp"
		c.WordLists = []string{"abstract any as async await bigint boolean break case catch class const constructor continue debugger declare default delete do else enum export extends false finally for from function get if implements import in instanceof interface keyof let module namespace never new null number object of package private protected public readonly return set static string super switch symbol this throw true try type typeof undefined unique unknown var void while with yield"}
		c.Properties = append(c.Properties, Property{"lexer.cpp.backquoted.strings", "1"}, Property{"lexer.cpp.escape.sequence", "1"})
	case SQL:
		c.Lexer = "sql"
		c.WordLists = []string{"add all alter and any as asc begin between by case check column commit constraint create cross database default delete desc distinct drop else end except exists false foreign from full function grant group having in index inner insert intersect into is join key left like limit not null offset on or order outer primary procedure references returning right rollback schema select set table then top transaction trigger true union unique update using values view when where with"}
	case Shell:
		c.Lexer = "bash"
		c.WordLists = []string{"alias bg break case cd command continue declare do done echo elif else esac eval exec exit export false fg fi for function getopts hash if in jobs kill let local printf pwd read readonly return set shift source test then time trap true type typeset ulimit umask unalias unset until wait while"}
	case HTML:
		c.Lexer = "hypertext"
		c.Properties = append(c.Properties, Property{"lexer.html.allow.asp", "0"}, Property{"lexer.html.allow.php", "0"})
	case CSS:
		c.Lexer = "css"
	case YAML:
		c.Lexer = "yaml"
		c.WordLists = []string{"false null true yes no on off"}
	case Markdown:
		c.Lexer = "markdown"
	case INI:
		c.Lexer = "props"
	case Makefile:
		c.Lexer = "makefile"
	case Diff:
		c.Lexer = "diff"
	case Rust:
		c.Lexer = "rust"
		c.WordLists = []string{"Self as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self static struct super trait true type unsafe use where while"}
	case Java:
		c.Lexer = "cpp"
		c.WordLists = []string{"abstract assert boolean break byte case catch char class const continue default do double else enum extends final finally float for goto if implements import instanceof int interface long native new package private protected public record return sealed short static strictfp super switch synchronized this throw throws transient true false null try var void volatile while yield"}
	case CSharp:
		c.Lexer = "cpp"
		c.WordLists = []string{"abstract as async await base bool break byte case catch char checked class const continue decimal default delegate do double else enum event explicit extern false finally fixed float for foreach goto if implicit in int interface internal is lock long namespace new null object operator out override params private protected public readonly record ref return sbyte sealed short sizeof stackalloc static string struct switch this throw true try typeof uint ulong unchecked unsafe ushort using var virtual void volatile while yield"}
	default:
		return Configuration{}, ErrInvalid
	}
	return c, nil
}

// DetectLanguage определяет подсветку по имени и расширению файла.
func DetectLanguage(path string) Language {
	name := strings.ToLower(filepath.Base(path))
	if name == "makefile" || name == "gnumakefile" {
		return Makefile
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonl":
		return JSON
	case ".xml", ".xsd", ".xsl", ".xslt", ".svg", ".xhtml":
		return XML
	case ".c", ".h", ".cc", ".hh", ".cpp", ".hpp", ".cxx", ".hxx", ".ino":
		return CPP
	case ".go":
		return Go
	case ".py", ".pyw", ".pyi":
		return Python
	case ".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx":
		return JavaScript
	case ".sql":
		return SQL
	case ".sh", ".bash", ".zsh":
		return Shell
	case ".html", ".htm":
		return HTML
	case ".css":
		return CSS
	case ".yaml", ".yml":
		return YAML
	case ".md", ".markdown":
		return Markdown
	case ".ini", ".cfg", ".conf", ".properties":
		return INI
	case ".mk", ".mak":
		return Makefile
	case ".diff", ".patch":
		return Diff
	case ".rs":
		return Rust
	case ".java":
		return Java
	case ".cs":
		return CSharp
	}
	return Plain
}
