package matching

import (
	"fmt"
	"math"
	"reflect"
	"testing"
)

func TestCandidateConfigValidation(t *testing.T) {
	valid := Version1CandidateConfig()
	if err := (CandidateConfig{}).Validate(); err == nil {
		t.Fatal("Validate() accepted an uninitialized algorithm configuration")
	}
	if valid.AlgorithmVersion() != AlgorithmVersion1 ||
		valid.NameSimilarityThreshold() != 0.3 ||
		valid.MaxCandidates() != 50 {
		t.Fatalf("Version1CandidateConfig() = %#v", valid)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Version1CandidateConfig().Validate() error = %v", err)
	}
}

func TestCandidateDoesNotUseBirthDateFromIncompatibleRecordForStrongFeature(t *testing.T) {
	const dob = "1980-03-05"
	query := Query{EntityType: "person", Dates: map[string]string{"date_of_birth": dob}}
	evidence := CandidateEvidence{
		EntityID: "person", EntityType: "person", ExactFullName: true,
		Dates: map[string][]string{"date_of_birth": {dob}}, ConflictingEntityType: true,
	}
	candidates, err := GenerateCandidates(query, []CandidateEvidence{evidence}, CurrentCandidateConfig())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("GenerateCandidates() = %#v, %v", candidates, err)
	}
	candidate := candidates[0]
	if !reflect.DeepEqual(candidate.Conflicts, []string{"conflicting_entity_type"}) ||
		len(candidate.Features) != 1 || candidate.Features[0].Name != "exact_date_of_birth" ||
		candidate.Features[0].Strength != "weak" {
		t.Fatalf("incompatible source record evidence = %#v", candidate)
	}
}

func TestGenerateCandidatesRanksExactIdentifiersBeforeNamesDeterministically(t *testing.T) {
	query := Query{
		EntityType: "person",
		Names:      []string{"ada lovelace"},
		Identifiers: []Identifier{
			{Type: "registration", Value: "42", Jurisdiction: "GB"},
		},
	}
	evidence := []CandidateEvidence{
		{
			EntityID:   "00000000-0000-4000-8000-000000000003",
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "ada lovelace", Similarity: 1}},
			Identifiers: []Identifier{
				{Type: "registration", Value: "43", Jurisdiction: "GB"},
			},
		},
		{
			EntityID:   "00000000-0000-4000-8000-000000000002",
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "ada lovelace", Similarity: 1}},
			Identifiers: []Identifier{
				{Type: "registration", Value: "42", Jurisdiction: "GB"},
			},
		},
		{
			EntityID:   "00000000-0000-4000-8000-000000000001",
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "ada l.", Similarity: 0.5}},
		},
	}

	first, err := GenerateCandidates(query, evidence, Version1CandidateConfig())
	if err != nil {
		t.Fatalf("GenerateCandidates() error = %v", err)
	}
	second, err := GenerateCandidates(query, evidence, Version1CandidateConfig())
	if err != nil {
		t.Fatalf("GenerateCandidates() second call error = %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated generation differs:\nfirst: %#v\nsecond: %#v", first, second)
	}
	if len(first) != 3 ||
		first[0].EntityID != "00000000-0000-4000-8000-000000000002" ||
		first[1].EntityID != "00000000-0000-4000-8000-000000000003" ||
		first[2].EntityID != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("candidate order = %#v", first)
	}
	for _, candidate := range first {
		if candidate.Recommendation != "review" {
			t.Fatalf("generation must not make identity decisions: %#v", candidate)
		}
	}
	if len(first[1].Conflicts) != 1 || first[1].Conflicts[0] != "conflicting_identifier:registration:GB:" {
		t.Fatalf("identifier conflict = %#v", first[1].Conflicts)
	}
}

func TestGenerateCandidatesUsesFullDatesAndTypeFilter(t *testing.T) {
	query := Query{
		EntityType: "organization",
		Dates:      map[string]string{"registration_date": "2020-03-04"},
	}
	got, err := GenerateCandidates(query, []CandidateEvidence{
		{
			EntityID:   "matching-date",
			EntityType: "organization",
			Dates:      map[string][]string{"registration_date": {"2020-03-04"}},
		},
		{
			EntityID:   "conflicting-date",
			EntityType: "organization",
			Dates:      map[string][]string{"registration_date": {"2020-03-05"}},
		},
		{
			EntityID:   "wrong-type",
			EntityType: "person",
			Dates:      map[string][]string{"registration_date": {"2020-03-04"}},
		},
	}, Version1CandidateConfig())
	if err != nil {
		t.Fatalf("GenerateCandidates() error = %v", err)
	}
	if len(got) != 1 || got[0].EntityID != "matching-date" || got[0].Score != 0.8 {
		t.Fatalf("date candidates = %#v, want exact-date review candidate only", got)
	}
}

func TestNormalizeCandidateQueryRejectsConflictingDateAliases(t *testing.T) {
	query := Query{Dates: map[string]string{
		"date_of_birth":   "2000-01-01",
		" date_of_birth ": "2000-01-02",
	}}
	if _, err := NormalizeCandidateQuery(query); err == nil {
		t.Fatal("NormalizeCandidateQuery() accepted two dates for a canonical field")
	}
	query.Dates[" date_of_birth "] = " 2000-01-01 "
	got, err := NormalizeCandidateQuery(query)
	if err != nil || !reflect.DeepEqual(got.Dates, map[string]string{"date_of_birth": "2000-01-01"}) {
		t.Fatalf("date normalization: %v, %v", got.Dates, err)
	}
}

func TestGenerateCandidatesDistinguishesIdentifierNamespaceDelimiters(t *testing.T) {
	first := Identifier{Type: "a:b", Jurisdiction: "c", Value: "same"}
	second := Identifier{Type: "a", Jurisdiction: "b:c", Value: "same"}
	firstConflict, secondConflict := first, second
	firstConflict.Value, secondConflict.Value = "different", "different"
	query := Query{EntityType: "person", Identifiers: []Identifier{first, second}}
	evidence := []CandidateEvidence{
		{EntityID: "a", EntityType: "person", Identifiers: []Identifier{first}},
		{EntityID: "b", EntityType: "person", Identifiers: []Identifier{first, second, firstConflict, secondConflict}},
	}
	got, err := GenerateCandidates(query, evidence, Version2CandidateConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].EntityID != "b" || !reflect.DeepEqual(got[0].Features, []ScoreComponent{
		{Name: "exact_identifier:a%3Ab:c:", Score: 1},
		{Name: "exact_identifier:a:b%3Ac:", Score: 1},
	}) || !reflect.DeepEqual(got[0].Conflicts, []string{
		"conflicting_identifier:a%3Ab:c:", "conflicting_identifier:a:b%3Ac:",
	}) {
		t.Fatalf("identifier namespaces were conflated: %#v", got)
	}
}

func TestGenerateCandidatesUsesStoredValuesForExactEvidence(t *testing.T) {
	query := Query{
		EntityType: "person", Names: []string{"example person"},
		Identifiers: []Identifier{{Type: "registry", Value: "ID-42"}},
		Dates:       map[string]string{"date_of_birth": "2000-01-01"},
	}
	evidence := []CandidateEvidence{{
		EntityID: "entity", EntityType: "person",
		Names:       []NameEvidence{{NormalizedName: "example person"}},
		Identifiers: []Identifier{{Type: "registry", Value: " ID-42 "}},
		Dates:       map[string][]string{"date_of_birth": {" 2000-01-01 "}},
	}}
	got, err := GenerateCandidates(query, evidence, Version2CandidateConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Features, []ScoreComponent{{Name: "exact_name", Score: 1}}) ||
		!reflect.DeepEqual(got[0].Conflicts, []string{"conflicting_identifier:registry::"}) {
		t.Fatalf("stored evidence disagrees with exact search: %#v", got)
	}
}

func TestGenerateCandidatesUsesStrictNameSimilarityThreshold(t *testing.T) {
	query := Query{EntityType: "person", Names: []string{"query name"}}
	threshold := float32(Version1CandidateConfig().NameSimilarityThreshold())
	got, err := GenerateCandidates(query, []CandidateEvidence{
		{
			EntityID:   "at-threshold",
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "equal", Similarity: float64(threshold)}},
		},
		{
			EntityID:   "variant-at-threshold",
			EntityType: "person",
			Names: []NameEvidence{{
				NormalizedName: "variant equal",
				Similarity:     float64(threshold),
				VariantType:    NameVariantTransliteration,
				VariantVersion: Version1CandidateConfig().NameVariantVersion(),
			}},
		},
		{
			EntityID:   "above-threshold",
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "similar", Similarity: float64(math.Nextafter32(threshold, 1))}},
		},
	}, Version1CandidateConfig())
	if err != nil {
		t.Fatalf("GenerateCandidates() error = %v", err)
	}
	if len(got) != 1 || got[0].EntityID != "above-threshold" {
		t.Fatalf("threshold candidates = %#v, want only the score above 0.3", got)
	}
}

func TestGenerateCandidatesKeepsNameVariantsWeakAndVersioned(t *testing.T) {
	got, err := GenerateCandidates(
		Query{EntityType: "person", Names: []string{"ада лавлейс"}},
		[]CandidateEvidence{{
			EntityID:   "variant-only",
			EntityType: "person",
			Names: []NameEvidence{{
				NormalizedName: "ada lovelace",
				Similarity:     1,
				VariantType:    NameVariantTransliteration,
				VariantVersion: NameVariantVersion,
			}},
		}},
		CurrentCandidateConfig(),
	)
	if err != nil {
		t.Fatalf("GenerateCandidates() error = %v", err)
	}
	if len(got) != 1 || got[0].Recommendation != "review" || got[0].Score != MaximumWeakNameVariantScore {
		t.Fatalf("variant-only candidate = %#v, want a weak review candidate", got)
	}

	variantFeatureFound := false
	for _, feature := range got[0].Features {
		if feature.Name == "exact_name" {
			t.Fatal("variant-only match was treated as an exact name")
		}
		if feature.Name == "weak_name_variant_similarity" {
			variantFeatureFound = true
			if feature.VariantType != NameVariantTransliteration ||
				feature.VariantVersion != NameVariantVersion ||
				feature.Score != MaximumWeakNameVariantScore {
				t.Fatalf("variant feature = %#v", feature)
			}
		}
	}
	if !variantFeatureFound {
		t.Fatalf("candidate features = %#v, missing weak variant evidence", got[0].Features)
	}
}

func TestGenerateCandidatesRejectsUnknownNameVariantVersion(t *testing.T) {
	_, err := GenerateCandidates(
		Query{EntityType: "person", Names: []string{"иванов"}},
		[]CandidateEvidence{{
			EntityID:   "unknown-variant",
			EntityType: "person",
			Names: []NameEvidence{{
				NormalizedName: "ivanov",
				Similarity:     1,
				VariantType:    NameVariantTransliteration,
				VariantVersion: "graphx-name-variant/0.0.0",
			}},
		}},
		Version1CandidateConfig(),
	)
	if err == nil {
		t.Fatal("GenerateCandidates() accepted an unknown name variant version")
	}
}

func TestGenerateCandidatesEnforcesTopN(t *testing.T) {
	query := Query{EntityType: "person", Names: []string{"same"}}
	evidence := make([]CandidateEvidence, 0, 60)
	for i := 59; i >= 0; i-- {
		evidence = append(evidence, CandidateEvidence{
			EntityID:   fmt.Sprintf("%03d", i),
			EntityType: "person",
			Names:      []NameEvidence{{NormalizedName: "same", Similarity: 1}},
		})
	}
	got, err := GenerateCandidates(query, evidence, Version1CandidateConfig())
	if err != nil {
		t.Fatalf("GenerateCandidates() error = %v", err)
	}
	if len(got) != Version1CandidateConfig().MaxCandidates() {
		t.Fatalf("candidate count = %d, want %d", len(got), Version1CandidateConfig().MaxCandidates())
	}
	if got[0].EntityID != "000" || got[len(got)-1].EntityID != "049" {
		t.Fatalf("top-N order = first %q last %q", got[0].EntityID, got[len(got)-1].EntityID)
	}
}
