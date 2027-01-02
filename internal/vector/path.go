package vector

import (
	"log"
	"strings"
)

// ByPath has the encoded vectors of one document, the keys are from FormatPath
type ByPath map[string][]byte

// FormatPath returns the text that the tables of vectors have for a path of field names, as it is written in JQF.
// A search looks for the exact text, so each path has only one: a name is in quotes when it has anything but ASCII
// letters, digits and underscores, or starts with a digit. This does not depend on the keywords of JQF, as a new one
// would change the text
func FormatPath(names []string) string {
	var sb strings.Builder
	for i, name := range names {
		if i != 0 {
			sb.WriteByte('.')
		}
		if isPlain(name) {
			sb.WriteString(name)
			continue
		}

		sb.WriteByte('"')
		for j := range len(name) {
			if name[j] == '"' || name[j] == '\\' {
				sb.WriteByte('\\')
			}
			sb.WriteByte(name[j])
		}
		sb.WriteByte('"')
	}
	return sb.String()
}

func isPlain(name string) bool {
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isLetter && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// ParsePath returns the field names of a text from FormatPath
func ParsePath(text string) []string {
	var names []string
	for {
		name, rest := nextName(text)
		names = append(names, name)
		if rest == "" {
			return names
		}
		if rest[0] != '.' {
			log.Panicf("BUG: invalid path of a vector: %q", text)
		}
		text = rest[1:]
	}
}

// nextName returns the first name of the text, and what is after it
func nextName(text string) (string, string) {
	if !strings.HasPrefix(text, `"`) {
		if i := strings.IndexByte(text, '.'); i != -1 {
			return text[:i], text[i:]
		}
		return text, ""
	}

	var name strings.Builder
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '"':
			return name.String(), text[i+1:]
		case '\\':
			i++
		}
		if i < len(text) {
			name.WriteByte(text[i])
		}
	}
	log.Panicf("BUG: invalid path of a vector: %q", text)
	return "", "" // not reachable
}
