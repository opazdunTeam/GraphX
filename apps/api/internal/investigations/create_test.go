package investigations

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeSubject(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "Cyrillic keeps every name component",
			input:    "  ИВАНОВ   Иван\tИванович ",
			expected: "иванов иван иванович",
		},
		{
			name:     "Latin Unicode canonical composition",
			input:    "  E\u0301LODIE   O'NEILL ",
			expected: "élodie o'neill",
		},
		{
			name:     "compound name punctuation and initials",
			input:    "Jean‑Luc O’NEILL-Smith D. Jr.",
			expected: "jean‑luc o’neill-smith d. jr.",
		},
		{
			name:     "Unicode case folding",
			input:    "Straße",
			expected: "strasse",
		},
		{
			name:     "Unicode case folding of both Cherokee forms",
			input:    "\u13a0\u13f0 \uab70\u13f8",
			expected: "\u13a0\u13f0 \u13a0\u13f0",
		},
		{
			name:     "empty whitespace components collapse without loss",
			input:    "\u00a0Ada\t\tLovelace \n",
			expected: "ada lovelace",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rawName := tt.input
			normalized, err := NormalizeSubject(Subject{Type: "person", Name: &rawName})
			if err != nil {
				t.Fatalf("NormalizeSubject() error = %v", err)
			}
			if normalized.Name == nil || *normalized.Name != tt.expected {
				t.Fatalf("normalized name = %v, want %q", normalized.Name, tt.expected)
			}
			if rawName != tt.input {
				t.Fatalf("raw input changed to %q, want %q", rawName, tt.input)
			}
			if normalized.NormalizationVersion != SubjectNameNormalizationVersion {
				t.Fatalf("normalization version = %q, want %q",
					normalized.NormalizationVersion, SubjectNameNormalizationVersion)
			}
		})
	}

	name := "  Ada   LOVELACE "
	normalized, err := NormalizeSubject(Subject{
		Type: "person",
		Name: &name,
		Identifiers: map[string]string{
			" Registration Number ": " 42 ",
		},
	})
	if err != nil {
		t.Fatalf("NormalizeSubject() error = %v", err)
	}
	if normalized.Name == nil || *normalized.Name != "ada lovelace" {
		t.Fatalf("normalized name = %v, want ada lovelace", normalized.Name)
	}
	if normalized.Identifiers["registration_number"] != "42" {
		t.Fatalf("normalized identifiers = %#v", normalized.Identifiers)
	}
}

func TestNormalizeSubjectRejectsEmptyNameComponents(t *testing.T) {
	for _, name := range []string{"", " \t\u00a0\n"} {
		if _, err := NormalizeSubject(Subject{Type: "person", Name: &name}); err == nil {
			t.Errorf("NormalizeSubject(%q) error = nil, want validation error", name)
		}
	}
}

func TestNormalizeSubjectLongCombiningSequence(t *testing.T) {
	acuteMarks := strings.Repeat("\u0301", 30)
	for _, tt := range []struct {
		input string
		want  string
	}{
		{input: "A" + acuteMarks + "\u0323", want: "\u1ea1" + acuteMarks},
		{input: "A\u0323" + acuteMarks, want: "\u1ea1" + acuteMarks},
		{input: "A" + acuteMarks + "\u034f\u0323", want: "\u00e1" + strings.Repeat("\u0301", 29) + "\u034f\u0323"},
		{input: acuteMarks + "\u0323 \u1100\u1161", want: "\u0323" + acuteMarks + " \uac00"},
	} {
		normalized, err := NormalizeSubject(Subject{Type: "person", Name: &tt.input})
		if err != nil {
			t.Fatal(err)
		}
		if got := *normalized.Name; got != tt.want {
			t.Errorf("NormalizeSubject(%+q) = %+q, want %+q", tt.input, got, tt.want)
		}
	}
}

func TestNormalizeSubjectIdentifierOnlyHasNoNameVersion(t *testing.T) {
	normalized, err := NormalizeSubject(Subject{
		Type:        "organization",
		Identifiers: map[string]string{"registration number": "42"},
	})
	if err != nil {
		t.Fatalf("NormalizeSubject() error = %v", err)
	}
	if normalized.NormalizationVersion != "" {
		t.Fatalf("normalization version = %q, want empty for identifier-only subject",
			normalized.NormalizationVersion)
	}
}

func TestMarshalNormalizedSubjectPreservesNameAndVersion(t *testing.T) {
	const version = "graphx-subject-name/1.0.0"
	name := "\u00e1" + strings.Repeat("\u0301", 29) + "\u034f\u0323"
	raw, err := MarshalNormalizedSubject(Subject{
		Type:                 "person",
		Name:                 &name,
		NormalizationVersion: version,
	})
	if err != nil {
		t.Fatalf("MarshalNormalizedSubject() error = %v", err)
	}
	var result map[string]string
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode normalized subject: %v", err)
	}
	if result["name"] != name {
		t.Fatalf("normalized name = %q, want %q", result["name"], name)
	}
	if result["normalization_version"] != version {
		t.Fatalf("normalization version = %q, want %q", result["normalization_version"], version)
	}
}

func TestMarshalNormalizedSubjectRequiresNameAndVersionTogether(t *testing.T) {
	name := "ada lovelace"
	for _, subject := range []Subject{
		{Type: "person", Name: &name},
		{Type: "person", NormalizationVersion: SubjectNameNormalizationVersion},
	} {
		if _, err := MarshalNormalizedSubject(subject); err == nil {
			t.Errorf("MarshalNormalizedSubject(%#v) error = nil, want validation error", subject)
		}
	}
}

func TestNormalizeSubjectRejectsInvalidInput(t *testing.T) {
	empty := " "
	tests := []Subject{
		{Type: "company", Name: &empty},
		{Type: "person", Name: &empty},
		{Type: "person", Identifiers: map[string]string{"": "42"}},
		{Type: "organization", Identifiers: map[string]string{"id": " "}},
	}
	for _, subject := range tests {
		if _, err := NormalizeSubject(subject); err == nil {
			t.Errorf("NormalizeSubject(%#v) error = nil, want validation error", subject)
		}
	}
}
