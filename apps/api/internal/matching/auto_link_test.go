package matching

import (
	"slices"
	"testing"
)

func TestAutomaticCandidateRequiresStrongEvidenceAndNoConflicts(t *testing.T) {
	const dob = "1980-03-05"
	for _, tt := range []struct {
		name        string
		evidence    CandidateEvidence
		queryClash  bool
		wantFeature bool
		wantClash   string
		wantSelect  bool
	}{
		{name: "strong", evidence: CandidateEvidence{
			ExactFullName: true, Dates: map[string][]string{"date_of_birth": {dob}},
		}, wantFeature: true, wantSelect: true},
		{name: "name only", evidence: CandidateEvidence{ExactFullName: true}},
		{name: "date only", evidence: CandidateEvidence{Dates: map[string][]string{"date_of_birth": {dob}}}},
		{name: "identifier only", evidence: CandidateEvidence{Identifiers: []Identifier{{Type: "registry", Value: "id"}}}},
		{name: "birth date conflict", evidence: CandidateEvidence{
			ExactFullName: true, Dates: map[string][]string{"date_of_birth": {dob, "1980-03-06"}},
		}, wantFeature: true, wantClash: "conflicting_date_of_birth"},
		{name: "conflicting query birth dates", evidence: CandidateEvidence{
			ExactFullName: true, Dates: map[string][]string{"date_of_birth": {dob}},
		}, queryClash: true, wantClash: "conflicting_query_date_of_birth"},
		{name: "identifier conflict", evidence: CandidateEvidence{
			ExactFullName: true, Dates: map[string][]string{"date_of_birth": {dob}},
			Identifiers: []Identifier{{Type: "registry", Value: "other"}},
		}, wantFeature: true, wantClash: "conflicting_identifier:registry::"},
		{name: "different entity type", evidence: CandidateEvidence{
			EntityType: "organization", ExactFullName: true, Dates: map[string][]string{"date_of_birth": {dob}},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := CurrentCandidateConfig()
			query := Query{
				EntityType: "person", Names: []string{"mira roven"},
				Dates: map[string]string{"date_of_birth": dob}, ConflictingDateOfBirth: tt.queryClash,
				Identifiers: []Identifier{{Type: "registry", Value: "id"}},
			}
			if tt.queryClash {
				delete(query.Dates, "date_of_birth")
			}
			evidence := tt.evidence
			evidence.EntityID = "candidate"
			if evidence.EntityType == "" {
				evidence.EntityType = "person"
			}
			evidence.Names = []NameEvidence{{NormalizedName: "mira roven"}}
			candidates, err := GenerateCandidates(query, []CandidateEvidence{evidence}, config)
			if err != nil {
				t.Fatal(err)
			}
			if evidence.EntityType != "person" {
				if len(candidates) != 0 {
					t.Fatalf("cross-type candidates = %#v", candidates)
				}
				return
			}
			if len(candidates) != 1 {
				t.Fatalf("candidates = %#v, want one", candidates)
			}
			candidate := candidates[0]
			hasStrong := false
			for _, feature := range candidate.Features {
				if feature.Version != ScoringVersion || (feature.Strength != "strong" && feature.Strength != "weak") {
					t.Fatalf("unversioned or unclassified feature: %#v", feature)
				}
				if feature.Name == ExactFullNameAndBirthDate && feature.Strength == "strong" {
					hasStrong = true
				}
			}
			if hasStrong != tt.wantFeature || (tt.wantClash != "" && !slices.Contains(candidate.Conflicts, tt.wantClash)) {
				t.Fatalf("unexpected evidence: %#v", candidate)
			}
			if candidate.Recommendation != "review" ||
				(SelectAutomaticCandidate(candidates, config) != "") != tt.wantSelect {
				t.Fatalf("unexpected automatic selection: %#v", candidate)
			}
		})
	}
}

func TestAutomaticCandidateAbstainsForCompetingOrTruncatedResults(t *testing.T) {
	config := CurrentCandidateConfig()
	first := Candidate{
		EntityID: "first", AlgorithmVersion: AlgorithmVersion4,
		Features: []ScoreComponent{{Name: ExactFullNameAndBirthDate, Version: ScoringVersion, Strength: "strong"}},
	}
	second := first
	second.EntityID = "second"
	if got := SelectAutomaticCandidate([]Candidate{first, second}, config); got != "" {
		t.Fatalf("automatic selection with two eligible candidates = %q", got)
	}
	saturated := make([]Candidate, config.MaxCandidates())
	saturated[0] = first
	if got := SelectAutomaticCandidate(saturated, config); got != "" {
		t.Fatalf("automatic selection at the search limit = %q", got)
	}
	if got := SelectAutomaticCandidate([]Candidate{first}, Version3CandidateConfig()); got != "" {
		t.Fatalf("legacy automatic selection = %q", got)
	}
}

func TestAutomaticCandidateBlocksInternalIdentifierConflicts(t *testing.T) {
	first := Identifier{Type: "registry", Value: "id-1", Jurisdiction: "GB"}
	second := first
	second.Value = "id-2"
	nonCanonical := second
	nonCanonical.Type = "registry "
	for _, tt := range []struct {
		name        string
		queryIDs    []Identifier
		evidenceIDs []Identifier
		wantClash   string
	}{
		{name: "duplicates are consistent", queryIDs: []Identifier{first, first}, evidenceIDs: []Identifier{first, first}},
		{name: "query conflict without comparable candidate ID", queryIDs: []Identifier{first, second},
			wantClash: "conflicting_query_identifier:registry:GB:"},
		{name: "candidate conflict without comparable query ID", evidenceIDs: []Identifier{first, second},
			wantClash: "conflicting_candidate_identifier:registry:GB:"},
		{name: "unusable candidate namespace", queryIDs: []Identifier{first}, evidenceIDs: []Identifier{nonCanonical},
			wantClash: "unusable_candidate_identifier"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := CurrentCandidateConfig()
			query := Query{
				EntityType: "person", Identifiers: tt.queryIDs,
				Dates: map[string]string{"date_of_birth": "1980-03-05"},
			}
			evidence := CandidateEvidence{
				EntityID: "candidate", EntityType: "person", Identifiers: tt.evidenceIDs,
				ExactFullName: true, Dates: map[string][]string{"date_of_birth": {"1980-03-05"}},
			}
			candidates, err := GenerateCandidates(query, []CandidateEvidence{evidence}, config)
			if err != nil || len(candidates) != 1 {
				t.Fatalf("GenerateCandidates() = %#v, %v", candidates, err)
			}
			if tt.wantClash != "" && !slices.Contains(candidates[0].Conflicts, tt.wantClash) {
				t.Fatalf("conflicts = %v, want %q", candidates[0].Conflicts, tt.wantClash)
			}
			if selected := SelectAutomaticCandidate(candidates, config); (selected == "") != (tt.wantClash != "") {
				t.Fatalf("selected = %q, conflicts = %v", selected, candidates[0].Conflicts)
			}
		})
	}
}

func TestAutomaticCandidateAbstainsWhenAnotherEntityMatchesExactIdentifier(t *testing.T) {
	identifier := Identifier{Type: "registry", Value: "id-1"}
	query := Query{
		EntityType: "person", Identifiers: []Identifier{identifier},
		Dates: map[string]string{"date_of_birth": "1980-03-05"},
	}
	evidence := []CandidateEvidence{
		{EntityID: "same-name-and-date", EntityType: "person", ExactFullName: true,
			Dates: map[string][]string{"date_of_birth": {"1980-03-05"}}},
		{EntityID: "same-identifier", EntityType: "person", Identifiers: []Identifier{identifier}, ExactFullName: true,
			Dates: map[string][]string{"date_of_birth": {"1980-03-06"}}},
	}
	config := CurrentCandidateConfig()
	candidates, err := GenerateCandidates(query, evidence, config)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("GenerateCandidates() = %#v, %v", candidates, err)
	}
	if got := SelectAutomaticCandidate(candidates, config); got != "" {
		t.Fatalf("automatic selection with competing identifier = %q", got)
	}
	withoutCompetitor, err := GenerateCandidates(query, evidence[:1], config)
	if err != nil {
		t.Fatal(err)
	}
	if got := SelectAutomaticCandidate(withoutCompetitor, config); got != "same-name-and-date" {
		t.Fatalf("selection without identifier competitor = %q", got)
	}
}
