package investigations

import (
	"encoding/json"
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

func TestMarshalNormalizedSubjectIncludesNameNormalizationVersion(t *testing.T) {
	name := "  ИВАНОВ\tИванович "
	raw, err := MarshalNormalizedSubject(Subject{Type: "person", Name: &name})
	if err != nil {
		t.Fatalf("MarshalNormalizedSubject() error = %v", err)
	}
	var result map[string]string
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode normalized subject: %v", err)
	}
	if result["name"] != "иванов иванович" {
		t.Fatalf("normalized name = %q, want %q", result["name"], "иванов иванович")
	}
	if result["normalization_version"] != SubjectNameNormalizationVersion {
		t.Fatalf("normalization version = %q, want %q",
			result["normalization_version"], SubjectNameNormalizationVersion)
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
