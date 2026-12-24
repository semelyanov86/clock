package wikiquote

import (
	"html"
	"regexp"
	"strings"
	"unicode"

	"github.com/semelyanov86/clock/internal/model"
)

var (
	commentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	quoteRe   = regexp.MustCompile(`(?i)\{\{\s*cquote\s*\|`)
	// pauseRe finds {{Кс|N}}, the spacer the editors put between a translated
	// quote and its original.
	pauseRe = regexp.MustCompile(`(?i)\{\{\s*кс\s*[|}]`)
	smallRe = regexp.MustCompile(`(?is)<small>.*?</small>`)
	breakRe = regexp.MustCompile(`(?i)<br\s*/?>`)
	tagRe   = regexp.MustCompile(`<[^<>]*>`)
	// linkRe matches [[page]] and [[page|label]]; the label is what is shown.
	linkRe = regexp.MustCompile(`\[\[(?:[^\[\]|]*\|)?([^\[\]|]*)\]\]`)
)

// parseQuotes returns the {{cquote|text|автор=…}} entries of a wiki page as
// plain text. An entry without a text is left out; the author is optional.
func parseQuotes(wikitext string) []model.Quote {
	wikitext = commentRe.ReplaceAllString(wikitext, "")
	var out []model.Quote
	for _, loc := range quoteRe.FindAllStringIndex(wikitext, -1) {
		body, ok := templateBody(wikitext[loc[0]:])
		if !ok {
			continue
		}
		params := splitParams(body)[1:] // the first one is the template's name
		if len(params) == 0 {
			continue
		}
		q := model.Quote{Text: quoteText(params[0])}
		for _, p := range params[1:] {
			name, value, _ := strings.Cut(p, "=")
			if strings.EqualFold(strings.TrimSpace(name), "автор") {
				q.Author = authorText(value)
			}
		}
		if q.Text != "" {
			out = append(out, q)
		}
	}
	return out
}

// quoteText is the quote itself: without the source note in <small> and
// without the original that follows a translation.
func quoteText(s string) string {
	if loc := pauseRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	return plainText(smallRe.ReplaceAllString(s, ""))
}

// authorText is the first line of the attribution, without the closing dot.
func authorText(s string) string {
	first, _, _ := strings.Cut(plainText(s), "\n")
	return strings.TrimRight(first, " .,")
}

// plainText strips the wiki and HTML markup from s. Only <br> breaks a line, as
// on the wiki; other white space collapses.
func plainText(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = breakRe.ReplaceAllString(s, "\n")
	s = dropTemplates(s)
	s = linkRe.ReplaceAllString(s, "$1")
	s = tagRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "'''", "")
	s = strings.ReplaceAll(s, "''", "")
	s = html.UnescapeString(s)
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) { // direction marks and soft hyphens
			return -1
		}
		return r
	}, s)

	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// templateBody returns what is between the braces of the template s starts
// with, or false when it never closes.
func templateBody(s string) (string, bool) {
	depth := 0
	for i := 0; i+1 < len(s); {
		switch s[i : i+2] {
		case "{{":
			depth++
			i += 2
		case "}}":
			depth--
			if depth == 0 {
				return s[2:i], true
			}
			i += 2
		default:
			i++
		}
	}
	return "", false
}

// splitParams splits a template body at its own pipes, not at those of the
// links and templates inside it.
func splitParams(body string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(body); i++ {
		switch {
		case strings.HasPrefix(body[i:], "{{"), strings.HasPrefix(body[i:], "[["):
			depth++
			i++
		case strings.HasPrefix(body[i:], "}}"), strings.HasPrefix(body[i:], "]]"):
			depth--
			i++
		case body[i] == '|' && depth == 0:
			out = append(out, body[start:i])
			start = i + 1
		}
	}
	return append(out, body[start:])
}

// dropTemplates removes every template from s, nested ones included.
func dropTemplates(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			break
		}
		body, ok := templateBody(s[i:])
		if !ok {
			break
		}
		b.WriteString(s[:i])
		s = s[i+len(body)+4:]
	}
	b.WriteString(s)
	return b.String()
}
