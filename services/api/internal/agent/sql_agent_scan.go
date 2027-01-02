package agent

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// sqlToken is a word, quoted name, number or punctuation mark with its position
// in the query. The parts of a qualified name are one token, also with space or
// a comment around the dot. Comments and quoted values are no tokens.
type sqlToken struct {
	text       string
	start, end int
}

type sqlScan struct {
	sql    string
	tokens []sqlToken
	values [][2]int // contents of '...' values
	// plain says that every value can only be read as text: in '...' without a
	// prefix or a backslash, and not joined to the value before it.
	plain bool
	multi bool
}

// commandText is the query with its values blanked out, for the check for
// command words. The quotes stay, so that no new words arise. If one value is
// not plain, all of them stay.
func (s sqlScan) commandText() string {
	if !s.plain {
		return s.sql
	}
	text := []byte(s.sql)
	for _, value := range s.values {
		for i := value[0]; i < value[1]; i++ {
			text[i] = '.'
		}
	}
	return string(text)
}

func (s sqlScan) words() []string {
	var out []string
	for _, token := range s.tokens {
		out = append(out, token.text)
	}
	return out
}

// fields lists the names after a dot, in the form PostgreSQL looks them up.
// Besides a column each of them can be a function of the value before the dot
// (queryrights.NamesOther).
func (s sqlScan) fields() []string {
	var out []string
	for _, token := range s.tokens {
		var part strings.Builder
		quoted, field := false, false
		flush := func() {
			if field && part.Len() > 0 {
				out = append(out, part.String())
			}
			part.Reset()
		}
		for i := 0; i < len(token.text); i++ {
			switch ch := token.text[i]; {
			case ch == '"' && quoted && i+1 < len(token.text) && token.text[i+1] == '"':
				part.WriteByte(ch)
				i++
			case ch == '"':
				quoted = !quoted
			case quoted:
				part.WriteByte(ch)
			case ch == '.':
				flush()
				field = true
			default:
				part.WriteString(pgFoldASCII(token.text[i : i+1]))
			}
		}
		flush()
	}
	return out
}

// comparesUserID reports whether the query compares a column user_id with =.
func (s sqlScan) comparesUserID() bool {
	for i, token := range s.tokens[:max(len(s.tokens)-1, 0)] {
		name := pgNormalizeIdentifier(token.text)
		if s.tokens[i+1].text == "=" && name[strings.LastIndexByte(name, '.')+1:] == "user_id" {
			return true
		}
	}
	return false
}

// sqlItem is what the scanner has read last, comments and space aside.
type sqlItem int

const (
	sqlOther sqlItem = iota
	sqlName          // a dot continues it
	sqlDot           // a name continues it
	sqlValue
)

type sqlScanner struct {
	sqlScan
	pos  int
	last sqlItem
}

// sqlNumber is a number of PostgreSQL 18. The scanner refuses a letter, digit
// or underscore right after it, as PostgreSQL does.
var sqlNumber = regexp.MustCompile(`^(?:0[xX](?:_?[0-9A-Fa-f])+|0[oO](?:_?[0-7])+|0[bB](?:_?[01])+|` +
	`(?:[0-9](?:_?[0-9])*(?:\.(?:[0-9](?:_?[0-9])*)?)?|\.[0-9](?:_?[0-9])*)(?:[eE][-+]?[0-9](?:_?[0-9])*)?)`)

// scanSQL reads a query by the lexical rules of PostgreSQL 18
// (src/backend/parser/scan.l) with standard_conforming_strings on, which
// ExecuteSQL makes sure of. What it cannot read with certainty is an error:
// text the database refuses as well, parameters, and names with Unicode escapes.
func scanSQL(sql string) (sqlScan, error) {
	if !utf8.ValidString(sql) || strings.IndexByte(sql, 0) >= 0 {
		return sqlScan{}, errors.New("invalid text")
	}
	s := sqlScanner{sql: sql, plain: true}
	for s.pos < len(sql) {
		if err := s.next(); err != nil {
			return sqlScan{}, err
		}
	}
	return s.sqlScan, nil
}

func (s *sqlScanner) next() error {
	rest := s.sql[s.pos:]
	ch := rest[0]
	switch {
	case isSQLSpace(ch):
		s.pos++
	case strings.HasPrefix(rest, "--"):
		s.pos = lineEnd(s.sql, s.pos)
	case strings.HasPrefix(rest, "/*"):
		return s.blockComment()
	case ch == '\'':
		return s.quotedValue(0, false)
	case len(rest) > 1 && rest[1] == '\'' && strings.IndexByte("eEbBxXnN", ch) >= 0:
		return s.quotedValue(1, ch == 'e' || ch == 'E')
	case len(rest) > 2 && (ch == 'u' || ch == 'U') && rest[1] == '&' && rest[2] == '\'':
		return s.quotedValue(2, false)
	case len(rest) > 2 && (ch == 'u' || ch == 'U') && rest[1] == '&' && rest[2] == '"':
		return errors.New("unicode-escaped quoted identifiers are not allowed")
	case ch == '"':
		return s.quotedName()
	case ch == '$':
		return s.dollarValue()
	case sqlNumber.MatchString(rest):
		return s.number()
	case isSQLNameStart(ch):
		end := s.pos + 1
		for end < len(s.sql) && isSQLNamePart(s.sql[end]) {
			end++
		}
		s.name(end)
	case ch == '.':
		return s.dot()
	case ch == ';':
		s.multi = true
		s.pos++
		s.last = sqlOther
	case ch == '(' || ch == ')' || ch == ',' || isSQLOperatorPunct(ch):
		s.token(s.pos+1, sqlOther)
	default:
		return fmt.Errorf("unexpected character %q", ch)
	}
	return nil
}

// token adds the text up to end as a token of its own.
func (s *sqlScanner) token(end int, item sqlItem) {
	s.tokens = append(s.tokens, sqlToken{s.sql[s.pos:end], s.pos, end})
	s.pos, s.last = end, item
}

// extend adds the text up to end to the last token.
func (s *sqlScanner) extend(end int, item sqlItem) {
	token := &s.tokens[len(s.tokens)-1]
	token.text += s.sql[s.pos:end]
	token.end = end
	s.pos, s.last = end, item
}

func (s *sqlScanner) name(end int) {
	if s.last == sqlDot {
		s.extend(end, sqlName)
		return
	}
	s.token(end, sqlName)
}

func (s *sqlScanner) dot() error {
	switch s.last {
	case sqlDot:
		return errors.New("unexpected dot")
	case sqlName:
		s.extend(s.pos+1, sqlDot)
	default: // a field of the expression before it
		s.token(s.pos+1, sqlDot)
	}
	return nil
}

func (s *sqlScanner) quotedName() error {
	for i := s.pos + 1; i < len(s.sql); i++ {
		if s.sql[i] != '"' {
			continue
		}
		if i+1 < len(s.sql) && s.sql[i+1] == '"' {
			i++
			continue
		}
		if i == s.pos+1 {
			return errors.New("empty quoted identifier")
		}
		s.name(i + 1)
		return nil
	}
	return errors.New("unterminated quoted identifier")
}

func (s *sqlScanner) number() error {
	end := s.pos + len(sqlNumber.FindString(s.sql[s.pos:]))
	if end < len(s.sql) && (isSQLNameStart(s.sql[end]) || isSQLDigit(s.sql[end])) {
		return errors.New("trailing characters after a number")
	}
	s.token(end, sqlOther)
	return nil
}

// blockComment skips a comment, which may contain further comments.
func (s *sqlScanner) blockComment() error {
	depth := 0
	for i := s.pos; i+1 < len(s.sql); {
		switch s.sql[i : i+2] {
		case "/*":
			depth++
			i += 2
		case "*/":
			depth--
			i += 2
			if depth == 0 {
				s.pos = i
				return nil
			}
		default:
			i++
		}
	}
	return errors.New("unterminated block comment")
}

// quotedValue reads '...' after a prefix of the given length, together with
// the parts that continue it on later lines. They follow the rules of the
// first part.
func (s *sqlScanner) quotedValue(prefix int, escapes bool) error {
	if prefix > 0 || s.last == sqlValue {
		s.plain = false
	}
	for start := s.pos + prefix + 1; ; {
		end := closingQuote(s.sql, start, escapes)
		if end < 0 {
			return errors.New("unterminated string literal")
		}
		s.values = append(s.values, [2]int{start, end})
		if strings.IndexByte(s.sql[start:end], '\\') >= 0 {
			s.plain = false
		}
		s.pos, s.last = end+1, sqlValue
		quote := continuedAt(s.sql, s.pos)
		if quote < 0 {
			return nil
		}
		s.plain = false
		start = quote + 1
	}
}

// closingQuote finds the quote that ends the value whose contents begin at i.
func closingQuote(sql string, i int, escapes bool) int {
	for i < len(sql) {
		switch {
		case sql[i] == '\\' && escapes:
			i += 2
		case sql[i] != '\'':
			i++
		case i+1 < len(sql) && sql[i+1] == '\'':
			i += 2
		default:
			return i
		}
	}
	return -1
}

// continuedAt returns the opening quote of the next part of a value that ended
// before i, or -1. Between the parts stand only space and line comments with at
// least one line break.
func continuedAt(sql string, i int) int {
	lines := false
	for i < len(sql) {
		switch {
		case isSQLSpace(sql[i]):
			lines = lines || sql[i] == '\n' || sql[i] == '\r'
			i++
		case strings.HasPrefix(sql[i:], "--"):
			i = lineEnd(sql, i)
		case sql[i] == '\'' && lines:
			return i
		default:
			return -1
		}
	}
	return -1
}

// dollarValue reads $$...$$ or $tag$...$tag$.
func (s *sqlScanner) dollarValue() error {
	end := s.pos + 1
	for end < len(s.sql) && s.sql[end] != '$' && isSQLNamePart(s.sql[end]) {
		end++
	}
	if end >= len(s.sql) || s.sql[end] != '$' || isSQLDigit(s.sql[s.pos+1]) {
		return errors.New("unexpected dollar sign")
	}
	tag := s.sql[s.pos : end+1]
	length := strings.Index(s.sql[end+1:], tag)
	if length < 0 {
		return errors.New("unterminated dollar quote")
	}
	s.pos, s.last = end+1+length+len(tag), sqlValue
	s.plain = false
	return nil
}

// lineEnd returns the position of the line break after i, or the end.
func lineEnd(sql string, i int) int {
	if length := strings.IndexAny(sql[i:], "\n\r"); length >= 0 {
		return i + length
	}
	return len(sql)
}

// isSQLSpace knows the six characters that are space to PostgreSQL. Every
// character beyond ASCII is part of a name.
func isSQLSpace(b byte) bool {
	return b == ' ' || b >= '\t' && b <= '\r'
}

func isSQLDigit(b byte) bool { return b >= '0' && b <= '9' }

func isSQLNameStart(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b == '_' || b >= utf8.RuneSelf
}

func isSQLNamePart(b byte) bool {
	return isSQLNameStart(b) || isSQLDigit(b) || b == '$'
}
