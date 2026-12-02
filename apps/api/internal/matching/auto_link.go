package matching

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ScoringVersion            = "graphx-match-scoring/1"
	AutoLinkRuleVersion       = "graphx-auto-link/1"
	ExactFullNameAndBirthDate = "exact_full_name_and_date_of_birth"
	RecommendationAutoLink    = "auto_link"
)

func IsFullName(name string) bool {
	parts := strings.Fields(name)
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if utf8.RuneCountInString(part) < 2 || strings.IndexFunc(part, func(r rune) bool {
			return !unicode.IsLetter(r)
		}) >= 0 {
			return false
		}
	}
	return true
}

func hasMatchingBirthDate(query Query, dates map[string][]string) bool {
	birthDate := query.Dates["date_of_birth"]
	for _, date := range dates["date_of_birth"] {
		if date == birthDate {
			return true
		}
	}
	return false
}

func withinJurisdiction(jurisdiction string, identifiers []Identifier) bool {
	if jurisdiction == "" {
		return true
	}
	for _, identifier := range identifiers {
		if identifier.Jurisdiction == jurisdiction {
			return true
		}
	}
	return false
}

func SelectAutomaticCandidate(candidates []Candidate, config CandidateConfig) string {
	if config.AlgorithmVersion() != AlgorithmVersion4 || len(candidates) >= config.MaxCandidates() {
		return ""
	}
	var selected string
	for _, candidate := range candidates {
		if candidate.AlgorithmVersion != AlgorithmVersion4 || len(candidate.Conflicts) != 0 {
			continue
		}
		for _, feature := range candidate.Features {
			if feature.Name != ExactFullNameAndBirthDate || feature.Version != ScoringVersion || feature.Strength != "strong" {
				continue
			}
			if selected != "" {
				return ""
			}
			selected = candidate.EntityID
			break
		}
	}
	if selected != "" {
		for _, candidate := range candidates {
			if candidate.EntityID != selected && candidateRank(candidate).identifierCount > 0 {
				return ""
			}
		}
	}
	return selected
}
