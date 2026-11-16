package highlight

// Номера стилей соответствуют SciLexer.h закреплённой версии Lexilla.
var (
	cppRoles      = [...]Role{1: Comment, 2: Comment, 3: Comment, 4: Number, 5: Keyword, 6: String, 7: String, 9: Keyword, 10: Operator, 12: ErrorRole, 13: String, 14: String, 15: Comment, 16: Keyword, 17: Comment, 18: ErrorRole, 19: Tag, 20: String, 21: String, 22: String, 23: Comment, 24: Comment, 25: String, 26: Comment, 27: String}
	pythonRoles   = [...]Role{1: Comment, 2: Number, 3: String, 4: String, 5: Keyword, 6: String, 7: String, 8: Tag, 9: Tag, 10: Operator, 12: Comment, 13: ErrorRole, 14: Keyword, 15: Attribute, 16: String, 17: String, 18: String, 19: String, 20: Attribute}
	rustRoles     = [...]Role{1: Comment, 2: Comment, 3: Comment, 4: Comment, 5: Number, 6: Keyword, 7: Keyword, 8: Keyword, 9: Keyword, 10: Keyword, 11: Keyword, 12: Keyword, 13: String, 14: String, 15: String, 16: Operator, 18: Attribute, 19: Keyword, 20: ErrorRole, 21: String, 22: String, 23: String, 24: String, 25: String}
	sqlRoles      = [...]Role{1: Comment, 2: Comment, 3: Comment, 4: Number, 5: Keyword, 6: String, 7: String, 8: Keyword, 9: Keyword, 10: Operator, 13: Comment, 15: Comment, 16: Keyword, 17: Comment, 18: ErrorRole, 23: Attribute, 24: Operator}
	shellRoles    = [...]Role{1: ErrorRole, 2: Comment, 3: Number, 4: Keyword, 5: String, 6: String, 7: Operator, 9: Attribute, 10: Attribute, 11: String, 12: Operator, 13: String}
	cssRoles      = [...]Role{1: Tag, 2: Tag, 3: Attribute, 4: ErrorRole, 5: Operator, 6: Attribute, 7: Attribute, 8: String, 9: Comment, 10: Tag, 11: Keyword, 12: Keyword, 13: String, 14: String, 15: Attribute, 16: Attribute, 17: Attribute, 18: Tag, 19: Attribute, 20: Attribute, 21: Tag, 22: Keyword, 23: Attribute}
	yamlRoles     = [...]Role{1: Comment, 2: Attribute, 3: Keyword, 4: Number, 5: Tag, 6: Operator, 7: String, 8: ErrorRole, 9: Operator}
	markdownRoles = [...]Role{2: Keyword, 3: Keyword, 4: String, 5: String, 6: Tag, 7: Tag, 8: Tag, 9: Tag, 10: Tag, 11: Tag, 12: Operator, 13: Operator, 14: Operator, 15: Comment, 16: Comment, 17: Operator, 18: Attribute, 19: String, 20: String, 21: String, 22: Operator, 23: String, 24: Attribute}
	iniRoles      = [...]Role{1: Comment, 2: Tag, 3: Operator, 4: String, 5: Attribute}
	makeRoles     = [...]Role{1: Comment, 2: Keyword, 3: Attribute, 4: Operator, 5: Tag, 9: ErrorRole}
	diffRoles     = [...]Role{1: Comment, 2: Keyword, 3: Tag, 4: Attribute, 5: ErrorRole, 6: InfoRole, 7: WarningRole, 8: InfoRole, 9: ErrorRole, 10: ErrorRole, 11: ErrorRole}
)

func developmentRole(language Language, style uint8) Role {
	var roles []Role
	switch language {
	case CPP, Go, JavaScript, Java, CSharp:
		roles = cppRoles[:]
	case Python:
		roles = pythonRoles[:]
	case Rust:
		roles = rustRoles[:]
	case SQL:
		roles = sqlRoles[:]
	case Shell:
		roles = shellRoles[:]
	case HTML:
		return RoleOf(XML, style)
	case CSS:
		roles = cssRoles[:]
	case YAML:
		roles = yamlRoles[:]
	case Markdown:
		roles = markdownRoles[:]
	case INI:
		roles = iniRoles[:]
	case Makefile:
		roles = makeRoles[:]
	case Diff:
		roles = diffRoles[:]
	}
	if int(style) < len(roles) {
		return roles[style]
	}
	return PlainText
}
