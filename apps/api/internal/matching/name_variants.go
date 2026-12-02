package matching

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	NameVariantVersion      = "graphx-name-variant/1.0.0"
	MaxNameVariantsPerName  = 32
	MaxNameVariantsPerQuery = 32

	NameVariantTransliteration              = "transliteration"
	NameVariantInitials                     = "initials"
	NameVariantTransliteratedInitials       = "transliterated_initials"
	NameVariantComponentOrder               = "component_order"
	NameVariantTransliteratedComponentOrder = "transliterated_component_order"
)

type NameVariant struct {
	Value   string
	Type    string
	Version string
}

func GenerateNameVariants(name, entityType string) []NameVariant {
	if len(name) > 512 {
		return nil
	}
	transliterationSupported := supportsNameVariantTransliteration(name)
	name = normalizeVariantName(name)
	if name == "" {
		return nil
	}

	variants := make([]NameVariant, 0, MaxNameVariantsPerName)
	seen := map[string]struct{}{name: {}}
	add := func(value, variantType string) {
		if len(variants) == MaxNameVariantsPerName || value == "" {
			return
		}
		value = normalizeVariantName(value)
		if value == "" || value == name {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		variants = append(variants, NameVariant{
			Value:   value,
			Type:    variantType,
			Version: NameVariantVersion,
		})
	}
	addTransliteration := func(value, variantType string) {
		if !transliterationSupported {
			return
		}
		for _, transliterated := range transliterateNameVariants(value) {
			add(transliterated, variantType)
		}
	}

	addTransliteration(name, NameVariantTransliteration)
	if entityType != "person" {
		return variants
	}

	initialVariants := nameInitialVariants(name)
	for _, value := range initialVariants {
		add(value, NameVariantInitials)
		addTransliteration(value, NameVariantTransliteratedInitials)
	}
	if reordered, ok := reorderNameComponents(name); ok {
		add(reordered, NameVariantComponentOrder)
		addTransliteration(reordered, NameVariantTransliteratedComponentOrder)
	}
	return variants
}

func supportsNameVariantTransliteration(value string) bool {
	for _, character := range norm.NFC.String(value) {
		switch {
		case unicode.In(character, unicode.Cyrillic):
			if _, ok := cyrillicTransliteration[unicode.ToLower(character)]; !ok {
				return false
			}
		case unicode.In(character, unicode.Latin):
			if character > unicode.MaxASCII {
				return false
			}
		case unicode.IsLetter(character):
			return false
		}
	}
	return true
}

func normalizeVariantName(value string) string {
	fields := strings.Fields(norm.NFC.String(value))
	if len(fields) == 0 {
		return ""
	}
	fold := cases.Fold()
	for index, field := range fields {
		fields[index] = norm.NFC.String(fold.String(field))
	}
	return strings.Join(fields, " ")
}

func nameInitialVariants(name string) []string {
	components := strings.Fields(name)
	if len(components) < 2 || len(components) > 6 {
		return nil
	}

	positions := [][]int{{0}, {len(components) - 1}}
	if len(components) >= 3 {
		allButLast := make([]int, len(components)-1)
		allButFirst := make([]int, len(components)-1)
		for index := range allButLast {
			allButLast[index] = index
			allButFirst[index] = index + 1
		}
		positions = append(positions, allButLast, allButFirst)
	} else {
		positions = append(positions, []int{0, 1})
	}

	variants := make([]string, 0, len(positions))
	seen := make(map[string]struct{}, len(positions))
	for _, indexes := range positions {
		parts := append([]string(nil), components...)
		changed := false
		for _, index := range indexes {
			initial, ok := nameInitial(parts[index])
			if !ok {
				continue
			}
			parts[index] = initial
			changed = true
		}
		if !changed {
			continue
		}
		variant := strings.Join(parts, " ")
		if _, exists := seen[variant]; exists {
			continue
		}
		seen[variant] = struct{}{}
		variants = append(variants, variant)
	}
	return variants
}

func nameInitial(component string) (string, bool) {
	trimmed := strings.TrimRight(component, ".")
	if trimmed == "" {
		return "", false
	}
	first, size := utf8.DecodeRuneInString(trimmed)
	if first == utf8.RuneError || !unicode.IsLetter(first) {
		return "", false
	}
	if size == len(trimmed) {
		return "", false
	}
	return string(first) + ".", true
}

func reorderNameComponents(name string) (string, bool) {
	components := strings.Fields(name)
	if len(components) < 2 || len(components) > 4 {
		return "", false
	}
	components[0], components[len(components)-1] =
		components[len(components)-1], components[0]
	return strings.Join(components, " "), true
}

func transliterateNameVariants(value string) []string {
	hasCyrillic, hasLatin := false, false
	for _, character := range value {
		switch {
		case unicode.In(character, unicode.Cyrillic):
			hasCyrillic = true
		case unicode.In(character, unicode.Latin):
			hasLatin = true
		}
	}
	if hasCyrillic == hasLatin {
		return nil
	}
	if hasCyrillic {
		profiles := []map[rune]string{
			nil,
			{'ж': "j", 'х': "h", 'й': "i", 'щ': "sch", 'ё': "e", 'ю': "iu", 'я': "ia", 'ь': ""},
			{'ё': "e", 'ю': "u", 'ь': ""},
		}
		variants := make([]string, 0, len(profiles))
		for _, profile := range profiles {
			if transliterated, ok := cyrillicToLatin(value, profile); ok {
				variants = append(variants, transliterated)
			}
		}
		return variants
	}
	variants := make([]string, 0, 4)
	for _, profile := range []struct {
		j, u string
	}{
		{j: "дж", u: "у"},
		{j: "дж", u: "ю"},
		{j: "ж", u: "у"},
		{j: "ж", u: "ю"},
	} {
		if transliterated, ok := latinToCyrillic(value, profile.j, profile.u); ok {
			variants = append(variants, transliterated)
		}
	}
	return variants
}

func cyrillicToLatin(value string, profile map[rune]string) (string, bool) {
	var result strings.Builder
	for _, character := range value {
		if replacement, ok := profile[character]; ok {
			result.WriteString(replacement)
			continue
		}
		if replacement, ok := cyrillicTransliteration[character]; ok {
			result.WriteString(replacement)
			continue
		}
		if unicode.IsLetter(character) {
			return "", false
		}
		result.WriteRune(character)
	}
	return result.String(), true
}

func latinToCyrillic(value, jTransliteration, uTransliteration string) (string, bool) {
	value = strings.ToLower(value)
	var result strings.Builder
	for index := 0; index < len(value); {
		character := value[index]
		if character < 'a' || character > 'z' {
			r, size := utf8.DecodeRuneInString(value[index:])
			if unicode.IsLetter(r) {
				return "", false
			}
			result.WriteRune(r)
			index += size
			continue
		}

		matched := false
		for _, digraph := range latinDigraphs {
			if strings.HasPrefix(value[index:], digraph.latin) {
				result.WriteString(digraph.cyrillic)
				index += len(digraph.latin)
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		replacement, ok := latinTransliteration[character]
		if character == 'j' {
			replacement, ok = jTransliteration, true
		} else if character == 'u' {
			replacement, ok = uTransliteration, true
		}
		if !ok {
			return "", false
		}
		result.WriteString(replacement)
		index++
	}
	return result.String(), true
}

type latinDigraph struct {
	latin    string
	cyrillic string
}

var latinDigraphs = [...]latinDigraph{
	{latin: "shch", cyrillic: "щ"},
	{latin: "zh", cyrillic: "ж"},
	{latin: "kh", cyrillic: "х"},
	{latin: "ts", cyrillic: "ц"},
	{latin: "ch", cyrillic: "ч"},
	{latin: "sh", cyrillic: "ш"},
	{latin: "yu", cyrillic: "ю"},
	{latin: "ya", cyrillic: "я"},
	{latin: "yo", cyrillic: "ё"},
	{latin: "ye", cyrillic: "е"},
	{latin: "iu", cyrillic: "ю"},
	{latin: "ei", cyrillic: "ей"},
}

var cyrillicTransliteration = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e",
	'ё': "yo", 'ж': "zh", 'з': "z", 'и': "i", 'й': "y", 'к': "k",
	'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r",
	'с': "s", 'т': "t", 'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts",
	'ч': "ch", 'ш': "sh", 'щ': "shch", 'ъ': `"`, 'ы': "y", 'ь': "'",
	'э': "e", 'ю': "yu", 'я': "ya",
}

var latinTransliteration = map[byte]string{
	'a': "а", 'b': "б", 'c': "к", 'd': "д", 'e': "е", 'f': "ф",
	'g': "г", 'h': "х", 'i': "и", 'j': "дж", 'k': "к", 'l': "л",
	'm': "м", 'n': "н", 'o': "о", 'p': "п", 'q': "к", 'r': "р",
	's': "с", 't': "т", 'u': "у", 'v': "в", 'w': "в", 'x': "кс",
	'y': "й", 'z': "з",
}
