package memorystore

import "strings"

const citationElement = "agent-memory-citation"

// CitationFilter hides private footers from streamed text. Its zero value is
// ready for one response. Only a bounded delimiter prefix survives a delta.
type CitationFilter struct {
	prefix     string
	depth      int
	literalEnd string
}

func (s *CitationFilter) Push(text string) string {
	return s.scan(text, nil)
}

// Only the complete-answer parser supplies visit. Slice the original bytes
// for XML validation without retaining or buffering hidden text during streaming.
func (s *CitationFilter) scan(text string, visit func(string)) string {
	const open = "<" + citationElement
	const closeTag = "</" + citationElement
	if s.prefix == "" && s.literalEnd == "" && !strings.Contains(text, "<") {
		if s.depth > 0 {
			return ""
		}
		return text
	}
	text = s.prefix + text
	s.prefix = ""
	var out strings.Builder
	var block string
scan:
	for len(text) > 0 {
		if end := s.literalEnd; end != "" {
			_, rest, found := strings.Cut(text, end)
			if !found {
				s.prefix = strings.Clone(text[max(0, len(text)-len(end)+1):])
				break
			}
			s.literalEnd = ""
			text = rest
			continue
		}
		i := strings.IndexByte(text, '<')
		if i < 0 {
			if s.depth == 0 {
				out.WriteString(text)
			}
			break
		}
		if s.depth == 0 {
			out.WriteString(text[:i])
		}
		text = text[i:]
		// An apparent closing tag in an XML literal cannot end the footer.
		if s.depth > 0 {
			for _, lit := range [...]struct{ start, end string }{
				{"<!--", "-->"}, {"<![CDATA[", "]]>"}, {"<?", "?>"},
			} {
				if strings.HasPrefix(text, lit.start) {
					s.literalEnd = lit.end
					text = text[len(lit.start):]
					continue scan
				}
				if strings.HasPrefix(lit.start, text) {
					s.prefix = strings.Clone(text)
					break scan
				}
			}
		}
		tag := open
		if s.depth > 0 && strings.HasPrefix(text, "</") {
			tag = closeTag
		}
		n := min(len(tag), len(text))
		if !strings.EqualFold(text[:n], tag[:n]) {
			if s.depth == 0 {
				out.WriteByte('<')
			}
			text = text[1:]
			continue
		}
		if n < len(tag) {
			s.prefix = strings.Clone(text)
			break
		}
		if tag == closeTag {
			text = strings.TrimLeft(text[n:], " \t\r\n\f")
			if text == "" {
				s.prefix = closeTag
				break
			}
			if text[0] == '>' {
				text = text[1:]
				s.depth--
				if s.depth == 0 && visit != nil {
					visit(block[:len(block)-len(text)])
				}
			}
		} else {
			if s.depth == 0 && visit != nil {
				block = text
			}
			s.depth++
			text = text[n:]
		}
	}
	return out.String()
}

// Finish flushes ordinary trailing text and discards any unclosed footer.
func (s *CitationFilter) Finish() string {
	tail := s.prefix
	if s.depth > 0 {
		tail = ""
	}
	*s = CitationFilter{}
	return tail
}
