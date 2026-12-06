package docs

import (
	"fmt"
	"html"
	"html/template"
	"strings"
)

// markdown renders a description: the subset of CommonMark the documents
// write. Blocks are separated by a blank line; a block is a paragraph, or
// a list whose every line starts with "- ". Inline, `code` spans; the rest
// is text, escaped. Anything else that reads as markdown (a link, emphasis,
// a heading, a numbered list, …) is an error, so a description never shows
// its markup.
func markdown(s string) (template.HTML, error) {
	if strings.TrimSpace(s) == "" {
		return "", nil
	}
	var b strings.Builder
	for block := range strings.SplitSeq(strings.TrimSpace(s), "\n\n") {
		lines := strings.Split(block, "\n")
		items := 0
		for _, line := range lines {
			if strings.HasPrefix(line, "- ") {
				items++
			}
		}
		switch items {
		case 0:
			text, err := inline(strings.Join(lines, " "))
			if err != nil {
				return "", err
			}
			b.WriteString("<p>" + string(text) + "</p>")
		case len(lines):
			b.WriteString("<ul>")
			for _, line := range lines {
				text, err := inline(strings.TrimPrefix(line, "- "))
				if err != nil {
					return "", err
				}
				b.WriteString("<li>" + string(text) + "</li>")
			}
			b.WriteString("</ul>")
		default:
			return "", fmt.Errorf("%w: a block mixes list items and text: %q", errUnsupported, block)
		}
	}
	return template.HTML(b.String()), nil
}

// inline renders one line of a description: text with `code` spans.
func inline(s string) (template.HTML, error) {
	parts := strings.Split(s, "`")
	if len(parts)%2 == 0 {
		return "", fmt.Errorf("%w: an unclosed code span: %q", errUnsupported, s)
	}
	var b strings.Builder
	for i, part := range parts {
		if i%2 == 1 {
			b.WriteString(string(code(part)))
			continue
		}
		if markup := markupIn(part); markup != "" {
			return "", fmt.Errorf("%w: markdown %s in %q", errUnsupported, markup, s)
		}
		b.WriteString(html.EscapeString(part))
	}
	return template.HTML(b.String()), nil
}

// markupIn names the markdown, beyond code spans, in text outside them.
func markupIn(text string) string {
	trimmed := strings.TrimSpace(text)
	switch {
	case strings.Contains(text, "]("):
		return "a link"
	case strings.ContainsAny(text, "*<>"):
		return "emphasis or HTML"
	case strings.HasPrefix(trimmed, "#"), strings.HasPrefix(trimmed, "> "):
		return "a heading or quote"
	case len(trimmed) > 2 && trimmed[0] >= '0' && trimmed[0] <= '9' && strings.HasPrefix(strings.TrimLeft(trimmed, "0123456789"), ". "):
		return "a numbered list"
	}
	return ""
}

// code is s as inline code.
func code(s string) template.HTML {
	return template.HTML("<code>" + html.EscapeString(s) + "</code>")
}
