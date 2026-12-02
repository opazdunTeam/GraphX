package investigations

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func NormalizeSubjectName(value string) string {
	components := strings.Fields(subjectNameNFC(value))
	fold := cases.Fold()
	for i, component := range components {
		folded := strings.Map(cherokeeFold, fold.String(component))
		components[i] = subjectNameNFC(folded)
	}
	return strings.Join(components, " ")
}

func cherokeeFold(char rune) rune {
	if '\u13f8' <= char && char <= '\u13fd' || '\uab70' <= char && char <= '\uabbf' {
		return unicode.ToUpper(char)
	}
	return char
}

func subjectNameNFC(value string) string {
	const joiner = "\u034f"
	normalized := norm.NFC.String(value)
	joiners := strings.Count(normalized, joiner)
	if joiners == 0 || joiners == strings.Count(value, joiner) {
		return normalized
	}

	type codePoint struct {
		char  rune
		class uint8
	}
	var decomposed []codePoint
	for _, original := range value {
		for _, char := range norm.NFD.String(string(original)) {
			decomposed = append(decomposed, codePoint{char, norm.NFD.PropertiesString(string(char)).CCC()})
		}
	}

	for start := 0; start < len(decomposed); {
		end := start + 1
		for end < len(decomposed) && decomposed[end].class != 0 {
			end++
		}
		slices.SortStableFunc(decomposed[start:end], func(a, b codePoint) int {
			return cmp.Compare(a.class, b.class)
		})
		start = end
	}

	result := make([]rune, 0, len(decomposed))
	starter := -1
	var previousClass uint8
	for _, current := range decomposed {
		if starter >= 0 && (previousClass == 0 || previousClass < current.class) {
			pair := norm.NFC.String(string(result[starter]) + string(current.char))
			if composed, width := utf8.DecodeRuneInString(pair); width == len(pair) {
				result[starter] = composed
				continue
			}
		}
		if current.class == 0 {
			starter = len(result)
		}
		result = append(result, current.char)
		previousClass = current.class
	}
	return string(result)
}
