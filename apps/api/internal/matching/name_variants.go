package matching

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	nameVariantVersion1     = "graphx-name-variant/1.0.0"
	NameVariantVersion      = "graphx-name-variant/1.1.0"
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
	return CurrentCandidateConfig().GenerateNameVariants(name, entityType)
}

func (c CandidateConfig) NameVariantVersion() string {
	if c.algorithmVersion == AlgorithmVersion3 {
		return NameVariantVersion
	}
	return nameVariantVersion1
}

func (c CandidateConfig) GenerateNameVariants(name, entityType string) []NameVariant {
	version := c.NameVariantVersion()
	return generateNameVariants(prepareNameVariantInput(name, version), entityType, version)
}

func (c CandidateConfig) GenerateNameVariantSets(names []string, entityType string) [][]NameVariant {
	version := c.NameVariantVersion()
	inputs := make([]nameVariantInput, 0, min(len(names), MaxNameVariantsPerQuery))
	seen := make(map[nameVariantInput]struct{}, MaxNameVariantsPerQuery)
	for _, name := range names {
		input := prepareNameVariantInput(name, version)
		if input.name == "" {
			continue
		}
		if version == NameVariantVersion {
			if _, duplicate := seen[input]; duplicate {
				continue
			}
			seen[input] = struct{}{}
		}
		inputs = append(inputs, input)
		if version == nameVariantVersion1 && len(inputs) == MaxNameVariantsPerQuery {
			break
		}
	}
	if version == NameVariantVersion {
		slices.SortFunc(inputs, func(a, b nameVariantInput) int {
			if order := strings.Compare(a.name, b.name); order != 0 {
				return order
			}
			if a.transliterate == b.transliterate {
				return 0
			}
			if a.transliterate {
				return -1
			}
			return 1
		})
	}
	inputs = inputs[:min(len(inputs), MaxNameVariantsPerQuery)]
	sets := make([][]NameVariant, 0, len(inputs))
	for _, input := range inputs {
		sets = append(sets, generateNameVariants(input, entityType, version))
	}
	return sets
}

type nameVariantInput struct {
	name          string
	transliterate bool
}

func prepareNameVariantInput(name, version string) nameVariantInput {
	if version == NameVariantVersion {
		name = norm.NFC.String(strings.Join(strings.Fields(name), " "))
	}
	if len(name) > 512 {
		return nameVariantInput{}
	}
	transliterationSupported := supportsNameVariantTransliteration(name)
	if version == NameVariantVersion {
		hasCyrillic, hasLatin := nameScripts(name)
		transliterationSupported = transliterationSupported && hasCyrillic != hasLatin
	}
	name = normalizeVariantName(name)
	if version == NameVariantVersion && len(name) > 512 {
		return nameVariantInput{}
	}
	return nameVariantInput{name: name, transliterate: transliterationSupported}
}

func generateNameVariants(input nameVariantInput, entityType, version string) []NameVariant {
	name := input.name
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
		if value == "" || (version == NameVariantVersion && len(value) > 512) {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		variants = append(variants, NameVariant{
			Value:   value,
			Type:    variantType,
			Version: version,
		})
	}
	addTransliteration := func(value, variantType string) {
		if !input.transliterate {
			return
		}
		for _, transliterated := range transliterateNameVariants(value, version) {
			add(transliterated, variantType)
		}
	}

	addTransliteration(name, NameVariantTransliteration)
	if entityType != "person" {
		return variants
	}

	initialVariants := nameInitialVariants(name, version)
	for _, value := range initialVariants {
		add(value, NameVariantInitials)
		if version == nameVariantVersion1 {
			addTransliteration(value, NameVariantTransliteratedInitials)
		}
	}
	for _, reordered := range reorderedNameComponents(name, version) {
		add(reordered, NameVariantComponentOrder)
		addTransliteration(reordered, NameVariantTransliteratedComponentOrder)
	}
	if version == NameVariantVersion && input.transliterate {
		for _, value := range initialVariants {
			addTransliteration(value, NameVariantTransliteratedInitials)
		}
		for _, transliterated := range transliterateNameVariants(name, version) {
			for _, value := range nameInitialVariants(transliterated, version) {
				add(value, NameVariantTransliteratedInitials)
			}
		}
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

func nameInitialVariants(name, version string) []string {
	components := strings.Fields(name)
	if len(components) < 2 || len(components) > 6 {
		return nil
	}

	positions := [][]int{{0}, {len(components) - 1}}
	if version == NameVariantVersion {
		for index := 1; index < len(components)-1; index++ {
			positions = append(positions, []int{index})
		}
	}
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

func reorderedNameComponents(name, version string) []string {
	components := strings.Fields(name)
	if len(components) < 2 || len(components) > 4 {
		return nil
	}
	last := len(components) - 1
	swapped := append([]string(nil), components...)
	swapped[0], swapped[last] = swapped[last], swapped[0]
	orders := []string{strings.Join(swapped, " ")}
	if version == NameVariantVersion && len(components) > 2 {
		orders = append(orders,
			components[last]+" "+strings.Join(components[:last], " "),
			strings.Join(components[1:], " ")+" "+components[0],
		)
	}
	return orders
}

func nameScripts(value string) (hasCyrillic, hasLatin bool) {
	for _, character := range value {
		switch {
		case unicode.In(character, unicode.Cyrillic):
			hasCyrillic = true
		case unicode.In(character, unicode.Latin):
			hasLatin = true
		}
	}
	return hasCyrillic, hasLatin
}

func transliterateNameVariants(value, version string) []string {
	hasCyrillic, hasLatin := nameScripts(value)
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
	profiles := []struct {
		j, u string
	}{
		{j: "дж", u: "у"},
		{j: "дж", u: "ю"},
		{j: "ж", u: "у"},
		{j: "ж", u: "ю"},
	}
	for _, profile := range profiles {
		if transliterated, ok := latinToCyrillic(value, profile.j, profile.u, false); ok {
			variants = append(variants, transliterated)
		}
	}
	if version == NameVariantVersion && strings.ContainsAny(value, "'\"") {
		for _, profile := range profiles {
			if transliterated, ok := latinToCyrillic(value, profile.j, profile.u, true); ok {
				variants = append(variants, transliterated)
			}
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

func latinToCyrillic(value, jTransliteration, uTransliteration string, transliterateSigns bool) (string, bool) {
	value = strings.ToLower(value)
	var result strings.Builder
	for index := 0; index < len(value); {
		character := value[index]
		if character < 'a' || character > 'z' {
			if transliterateSigns && index > 0 && value[index-1] >= 'a' && value[index-1] <= 'z' {
				if character == '\'' {
					result.WriteRune('ь')
					index++
					continue
				}
				if character == '"' && index+1 < len(value) && value[index+1] >= 'a' && value[index+1] <= 'z' {
					result.WriteRune('ъ')
					index++
					continue
				}
			}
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
