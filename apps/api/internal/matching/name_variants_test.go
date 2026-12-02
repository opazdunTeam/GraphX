package matching

import (
	"reflect"
	"strings"
	"testing"
)

func TestGenerateNameVariantsTransliteratesBothDirections(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantValue   string
		wantVariant string
	}{
		{
			name:        "Cyrillic to Latin",
			input:       "  ИВАНОВ   Иван ",
			wantValue:   "ivanov ivan",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Latin to Cyrillic",
			input:       "Ivanov Ivan",
			wantValue:   "иванов иван",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "alternate Latin spelling",
			input:       "Люмен Даль",
			wantValue:   "liumen dal",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Latin iu digraph",
			input:       "Liumen Dal",
			wantValue:   "люмен дал",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Latin u alternative",
			input:       "Lumen Dal",
			wantValue:   "люмен дал",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Cyrillic digraphs",
			input:       "Джон Щербаков",
			wantValue:   "dzhon shcherbakov",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Explicit Latin soft sign",
			input:       "Lyumen Dal'",
			wantValue:   "люмен даль",
			wantVariant: NameVariantTransliteration,
		},
		{
			name:        "Explicit Latin hard sign",
			input:       `Pod"yarkov`,
			wantValue:   "подъярков",
			wantVariant: NameVariantTransliteration,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			variants := GenerateNameVariants(tt.input, "person")
			variant, ok := findNameVariant(variants, tt.wantValue)
			if !ok {
				t.Fatalf("GenerateNameVariants() = %#v, missing %q", variants, tt.wantValue)
			}
			if variant.Type != tt.wantVariant || variant.Version != NameVariantVersion {
				t.Fatalf("variant metadata = %#v, want type %q version %q",
					variant, tt.wantVariant, NameVariantVersion)
			}
		})
	}

	variant, ok := findNameVariant(GenerateNameVariants("Жана Вейра", "person"), "j. veira")
	if !ok || variant.Type != NameVariantTransliteratedInitials {
		t.Fatalf("J. Veira variant = %#v, want transliterated initials", variant)
	}
	variant, ok = findNameVariant(GenerateNameVariants("J. Veira", "person"), "ж. вейра")
	if !ok || variant.Type != NameVariantTransliteration {
		t.Fatalf("Cyrillic J. Veira variant = %#v, want transliteration", variant)
	}
}

func TestGenerateNameVariantsCreatesBoundedInitialAndComponentOrderForms(t *testing.T) {
	name := "John Ronald Reuel Tolkien"
	first := GenerateNameVariants(name, "person")
	second := GenerateNameVariants(name, "person")
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated generation differs:\nfirst: %#v\nsecond: %#v", first, second)
	}
	if len(first) > MaxNameVariantsPerName {
		t.Fatalf("generated %d variants, maximum is %d", len(first), MaxNameVariantsPerName)
	}
	for _, variant := range first {
		if variant.Value == "john ronald reuel tolkien" {
			t.Fatal("original name must not be returned as a variant")
		}
		if variant.Version != NameVariantVersion || variant.Type == "" {
			t.Fatalf("variant lacks type/version metadata: %#v", variant)
		}
	}

	for _, expected := range []struct {
		value string
		type_ string
	}{
		{value: "j. ronald reuel tolkien", type_: NameVariantInitials},
		{value: "john r. reuel tolkien", type_: NameVariantInitials},
		{value: "tolkien ronald reuel john", type_: NameVariantComponentOrder},
		{value: "j. r. r. tolkien", type_: NameVariantInitials},
	} {
		variant, ok := findNameVariant(first, expected.value)
		if !ok || variant.Type != expected.type_ {
			t.Errorf("variant %q = %#v, want type %q", expected.value, variant, expected.type_)
		}
	}
}

func TestGenerateNameVariantsCoversGoldenNameOrders(t *testing.T) {
	for _, pair := range [][2]string{
		{"Селвин Ор Альв", "альв селвин ор"},
		{"Альв Селвин Ор", "селвин ор альв"},
	} {
		variant, ok := findNameVariant(GenerateNameVariants(pair[0], "person"), pair[1])
		if !ok || variant.Type != NameVariantComponentOrder {
			t.Errorf("order variant for %q = %#v, want %q", pair[0], variant, pair[1])
		}
	}
}

func TestGenerateNameVariantsAbbreviatesTransliteratedComponents(t *testing.T) {
	variant, ok := findNameVariant(GenerateNameVariants("Щера Альв", "person"), "s. al'v")
	if !ok || variant.Type != NameVariantTransliteratedInitials {
		t.Fatalf("transliterated initial variant = %#v", variant)
	}
}

func TestGenerateNameVariantsFiltersOversizedResults(t *testing.T) {
	for _, name := range []string{strings.Repeat("x", 512), strings.Repeat("щ", 256)} {
		if variants := GenerateNameVariants(name, "person"); len(variants) != 0 {
			t.Errorf("generated %d oversized variants", len(variants))
		}
	}
}

func TestGenerateNameVariantsChecksLengthAfterCanonicalComposition(t *testing.T) {
	composed := strings.Repeat("й", 130)
	decomposed := strings.Repeat("и\u0306", 130)
	want := GenerateNameVariants(composed, "person")
	if len(want) == 0 {
		t.Fatal("canonical input has no variants")
	}
	if got := GenerateNameVariants(decomposed, "person"); !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical equivalents yielded different variants: got %#v, want %#v", got, want)
	}
}

func TestLegacyCandidateConfigsKeepOriginalNameVariantRules(t *testing.T) {
	for _, config := range []CandidateConfig{Version1CandidateConfig(), Version2CandidateConfig()} {
		variants := config.GenerateNameVariants("Селвин Ор Альв", "person")
		if _, ok := findNameVariant(variants, "альв селвин ор"); ok {
			t.Errorf("%s unexpectedly includes rotation", config.AlgorithmVersion())
		}
		variant, ok := findNameVariant(variants, "альв ор селвин")
		if !ok || variant.Version != "graphx-name-variant/1.0.0" {
			t.Errorf("%s legacy variant = %#v", config.AlgorithmVersion(), variant)
		}
	}
}

func TestGenerateNameVariantsDoesNotReorderOrganizations(t *testing.T) {
	variants := GenerateNameVariants("North Star Holdings", "organization")
	for _, variant := range variants {
		if variant.Type == NameVariantInitials ||
			variant.Type == NameVariantTransliteratedInitials ||
			variant.Type == NameVariantComponentOrder ||
			variant.Type == NameVariantTransliteratedComponentOrder {
			t.Fatalf("organization received person-only variant: %#v", variant)
		}
	}
}

func TestGenerateNameVariantsPreservesUnsupportedAndMixedScripts(t *testing.T) {
	for _, name := range []string{"иван Ivan", "Élodie Smith", "   "} {
		for _, variant := range GenerateNameVariants(name, "organization") {
			if variant.Type == NameVariantTransliteration {
				t.Errorf("unsupported input %q was transliterated: %#v", name, variant)
			}
		}
	}
	for _, name := range []string{"Straße Holding", "İvan Petrov", "ﬃ Ivanov", "Иван Пetroв"} {
		for _, variant := range GenerateNameVariants(name, "person") {
			if variant.Type == NameVariantTransliteration ||
				variant.Type == NameVariantTransliteratedInitials ||
				variant.Type == NameVariantTransliteratedComponentOrder {
				t.Errorf("unsupported Latin input %q was transliterated: %#v", name, variant)
			}
		}
	}
	if got := GenerateNameVariants(strings.Repeat("a", 513), "person"); len(got) != 0 {
		t.Fatalf("oversized name generated %d variants, want none", len(got))
	}
}

func findNameVariant(variants []NameVariant, value string) (NameVariant, bool) {
	for _, variant := range variants {
		if variant.Value == value {
			return variant, true
		}
	}
	return NameVariant{}, false
}
