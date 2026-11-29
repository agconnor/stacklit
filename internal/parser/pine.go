package parser

import (
	"regexp"
	"strings"
)

// PineParser extracts structured information from TradingView Pine Script. The
// tree-sitter library has no Pine grammar, so it uses its own scanner.
type PineParser struct{}

// CanParse reports whether filename is a Pine script.
func (p *PineParser) CanParse(filename string) bool {
	return extIs(filename, ".pine", ".pinescript")
}

// Parse scans a Pine script.
func (p *PineParser) Parse(path string, content []byte) (*FileInfo, error) {
	return scanPine(path, content), nil
}

var (
	pineImportRe = regexp.MustCompile(`^import\s+([A-Za-z0-9_]+/[A-Za-z0-9_]+/\d+)(?:\s+as\s+[A-Za-z_]\w*)?$`)
	pineScriptRe = regexp.MustCompile(`^(indicator|study|strategy|library)\s*\(`)
	pineTitleRe  = regexp.MustCompile(`^(title\s*=\s*)?("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')$`)
	pineConstRe  = regexp.MustCompile(`^export\s+(const\s+(?:int|float|bool|color|string)\s+[A-Za-z_]\w*)\s*=`)
	pineTypeRe   = regexp.MustCompile(`^(export\s+)?(type|enum)\s+([A-Za-z_]\w*)$`)
	pineFuncRe   = regexp.MustCompile(`^(export\s+)?((?:method\s+)?[A-Za-z_]\w*)\s*\(`)
)

// pineStmt is a statement with comments removed and wrapped brackets joined.
type pineStmt struct {
	text     string
	indented bool
}

// scanPine reads top-level declarations, which start in the first column. A
// library exports only what is marked export; indicators and strategies have no
// such marker, so every top-level function and type is listed.
func scanPine(path string, content []byte) *FileInfo {
	info := &FileInfo{Path: path, Language: "pine", LineCount: countLines(content)}

	type decl struct {
		export, typeName string
		exported         bool
		fields           []string
	}
	var decls []*decl
	var open *decl // type or enum still collecting indented members
	library := false

	for _, st := range pineStatements(content) {
		if st.indented {
			if open != nil {
				open.fields = append(open.fields, truncSig(st.text, 120))
			}
			continue
		}
		open = nil
		if m := pineImportRe.FindStringSubmatch(st.text); m != nil {
			info.Imports = append(info.Imports, m[1])
		} else if m := pineScriptRe.FindStringSubmatch(st.text); m != nil {
			if m[1] == "library" {
				library = true
			} else {
				info.IsEntrypoint = true
			}
			name := m[1]
			if title := pineTitle(st.text[len(m[0]):]); title != "" {
				name += ` "` + title + `"`
			}
			decls = append(decls, &decl{export: name, exported: true})
		} else if m := pineConstRe.FindStringSubmatch(st.text); m != nil {
			decls = append(decls, &decl{export: m[1], exported: true})
		} else if m := pineTypeRe.FindStringSubmatch(st.text); m != nil {
			open = &decl{export: m[2] + " " + m[3], typeName: m[3], exported: m[1] != ""}
			decls = append(decls, open)
		} else if m := pineFuncRe.FindStringSubmatch(st.text); m != nil {
			end := pineClosingParen(st.text, len(m[0])-1)
			if end < 0 || !strings.HasPrefix(strings.TrimSpace(st.text[end+1:]), "=>") {
				continue
			}
			sig := m[2] + st.text[len(m[0])-1:end+1]
			decls = append(decls, &decl{export: truncSig(sig, 110), exported: m[1] != ""})
		}
	}

	acc := newTypeAcc()
	for _, d := range decls {
		if library && !d.exported {
			continue
		}
		info.Exports = append(info.Exports, d.export)
		if d.typeName != "" {
			acc.add(d.typeName, "")
			for _, f := range d.fields {
				acc.add(d.typeName, f)
			}
		}
	}
	info.Imports = pineClone(dedup(info.Imports))
	info.Exports = pineClone(dedup(info.Exports))
	acc.apply(info)
	for name, def := range info.TypeDefs {
		delete(info.TypeDefs, name) // reassigning would keep the old key
		info.TypeDefs[strings.Clone(name)] = strings.Clone(def)
	}
	return info
}

// pineClone copies each string, which may be a slice of a much larger one.
func pineClone(in []string) []string {
	for i := range in {
		in[i] = strings.Clone(in[i])
	}
	return in
}

// pineTitle returns the script title from the arguments that follow the "(" of
// a declaration: the title argument, or else a leading string.
func pineTitle(args string) string {
	depth, start, n := 0, 0, 0
	title := ""
	pineDelimiters(args, func(i int, c byte) bool {
		switch {
		case c == '(' || c == '[':
			depth++
		case depth > 0:
			if c != ',' {
				depth--
			}
		case c != ']': // a "," or the closing ")" ends an argument
			m := pineTitleRe.FindStringSubmatch(strings.TrimSpace(args[start:i]))
			start, n = i+1, n+1
			if m != nil && (m[1] != "" || n == 1) {
				title = stripQuotes(m[2])
				return false
			}
			return c == ','
		}
		return true
	})
	return title
}

// pineStatements splits src into statements in one pass, dropping blank lines
// and comments. A line that leaves a bracket or string open continues on the
// following lines.
func pineStatements(src []byte) []pineStmt {
	var (
		out            []pineStmt
		cur            strings.Builder
		gap            []byte // whitespace held back until more text follows
		last, quote    byte
		depth          int
		indented       bool
		wrapped        bool // cur continues onto the current line
		lineHasContent bool
		// unclosed notes the quotes whose search for a closing triple has
		// failed, so the rest of the file is not searched again.
		unclosed = map[byte]bool{}
	)
	write := func(b byte) {
		switch {
		case !lineHasContent && wrapped:
			if quote != 0 || (last != '(' && last != '[' && b != ')' && b != ']') {
				cur.WriteByte(' ')
			}
		case cur.Len() > 0:
			cur.Write(gap)
		}
		gap = gap[:0]
		cur.WriteByte(b)
		last, lineHasContent = b, true
	}
	writeString := func(s string) {
		for i := 0; i < len(s); i++ {
			write(s[i])
		}
	}
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, pineStmt{text: cur.String(), indented: indented})
			cur.Reset()
		}
		depth, quote, wrapped = 0, 0, false
	}
	lineStart := 0
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '\n':
			// A wrapped string continues only onto an indented line, so a
			// stray quote cannot swallow the rest of the file.
			if next := i + 1; quote != 0 && (next >= len(src) || (src[next] != ' ' && src[next] != '\t')) {
				quote = 0
			}
			if depth == 0 && quote == 0 {
				flush()
			} else {
				wrapped = true
			}
			gap, lineHasContent, lineStart = gap[:0], false, i+1
		case c == ' ' || c == '\t' || c == '\r':
			gap = append(gap, c)
		case quote == 0 && c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i+1 < len(src) && src[i+1] != '\n' {
				i++
			}
		default:
			if cur.Len() == 0 {
				indented = i > lineStart
			}
			if quote == 0 && !unclosed[c] && pineTripleStart(src, i) {
				if end := pineTripleEnd(src, i); end > 0 {
					writeString(pineQuoted(src[i+3 : end-3]))
					i = end - 1
					continue
				}
				unclosed[c] = true
			}
			write(c)
			switch {
			case quote != 0:
				if c == '\\' && i+1 < len(src) && src[i+1] != '\n' {
					i++
					write(src[i])
				} else if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'':
				quote = c
			case c == '(' || c == '[':
				depth++
			case c == ')' || c == ']':
				depth = max(depth-1, 0)
			}
		}
	}
	flush()
	return out
}

// pineQuoted rewrites the body of a triple-quoted string as a one-line string,
// so that nothing in it reads as code.
func pineQuoted(body []byte) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(body); i++ {
		switch c := body[i]; c {
		case '\\':
			if i+1 < len(body) && body[i+1] != '\n' && body[i+1] != '\r' {
				b.WriteByte(c)
				i++
				b.WriteByte(body[i])
			}
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteByte(' ')
		case '\r':
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// pineTripleStart reports whether three quotes start at i.
func pineTripleStart(src []byte, i int) bool {
	q := src[i]
	return (q == '"' || q == '\'') && i+2 < len(src) && src[i+1] == q && src[i+2] == q
}

// pineTripleEnd returns the index after the triple-quoted string starting at i,
// or 0 when it never closes.
func pineTripleEnd(src []byte, i int) int {
	q := src[i]
	for j := i + 3; j+2 < len(src); j++ {
		if src[j] == '\\' {
			j++
		} else if src[j] == q && src[j+1] == q && src[j+2] == q {
			return j + 3
		}
	}
	return 0
}

// pineClosingParen returns the index of the ")" matching the "(" at open, or -1.
func pineClosingParen(s string, open int) int {
	depth, found := 0, -1
	pineDelimiters(s[open:], func(i int, c byte) bool {
		switch c {
		case '(', '[':
			depth++
		case ')', ']':
			if depth--; depth == 0 {
				found = open + i
			}
		}
		return found < 0
	})
	return found
}

// pineDelimiters calls visit for each bracket and comma outside strings in a
// statement until it returns false.
func pineDelimiters(s string, visit func(i int, c byte) bool) {
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case strings.IndexByte("()[],", c) >= 0:
			if !visit(i, c) {
				return
			}
		}
	}
}
