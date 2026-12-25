package platform

import (
	"html/template"
	"regexp"
	"strings"
)

var (
	mdCode = regexp.MustCompile("`([^`]+)`")
	mdBold = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdLink = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	mdBare = regexp.MustCompile(`(^|[\s:])(https?://[^\s<]+[^\s<.,;)])`)
	mdNum  = regexp.MustCompile(`^\d+[.)] `)
)

// Markdown renders a safe subset: headings, lists, code, bold and links.
// All input is escaped before any markup is added.
func Markdown(s string) template.HTML {
	var b strings.Builder
	list, code := "", false
	end := func() {
		if list != "" {
			b.WriteString("</" + list + ">")
			list = ""
		}
	}
	inline := func(s string) string {
		s = template.HTMLEscapeString(s)
		if !mdLink.MatchString(s) {
			s = mdBare.ReplaceAllString(s, `$1<a href="$2" rel="noopener nofollow">$2</a>`)
		}
		s = mdLink.ReplaceAllString(s, `<a href="$2" rel="noopener nofollow">$1</a>`)
		return mdBold.ReplaceAllString(mdCode.ReplaceAllString(s, "<code>$1</code>"), "<b>$1</b>")
	}
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			end()
			if code = !code; code {
				b.WriteString("<pre>")
			} else {
				b.WriteString("</pre>")
			}
			continue
		}
		if code {
			b.WriteString(template.HTMLEscapeString(l) + "\n")
			continue
		}
		item := func(kind, text string) {
			if list != kind {
				end()
				list = kind
				b.WriteString("<" + kind + ">")
			}
			b.WriteString("<li>" + inline(text) + "</li>")
		}
		switch {
		case t == "":
			end()
		case strings.HasPrefix(t, "#"):
			end()
			b.WriteString("<h4>" + inline(strings.TrimSpace(strings.TrimLeft(t, "#"))) + "</h4>")
		case strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* "):
			item("ul", t[2:])
		case mdNum.MatchString(t):
			item("ol", mdNum.ReplaceAllString(t, ""))
		default:
			end()
			b.WriteString("<p>" + inline(t) + "</p>")
		}
	}
	end()
	if code {
		b.WriteString("</pre>")
	}
	return template.HTML(b.String())
}
