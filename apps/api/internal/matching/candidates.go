package matching

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	AlgorithmVersion1               = "entity-resolution/1"
	AlgorithmVersion2               = "entity-resolution/2"
	AlgorithmVersion3               = "entity-resolution/3"
	AlgorithmVersion4               = "entity-resolution/4"
	version1NameSimilarityThreshold = 0.3
	version1MaxCandidates           = 50
	MaximumWeakNameVariantScore     = 0.79
)

type CandidateConfig struct {
	algorithmVersion        string
	nameSimilarityThreshold float64
	maxCandidates           int
}

func Version1CandidateConfig() CandidateConfig {
	return CandidateConfig{
		algorithmVersion:        AlgorithmVersion1,
		nameSimilarityThreshold: version1NameSimilarityThreshold,
		maxCandidates:           version1MaxCandidates,
	}
}

func Version2CandidateConfig() CandidateConfig {
	config := Version1CandidateConfig()
	config.algorithmVersion = AlgorithmVersion2
	return config
}

func Version3CandidateConfig() CandidateConfig {
	config := Version2CandidateConfig()
	config.algorithmVersion = AlgorithmVersion3
	return config
}

func CurrentCandidateConfig() CandidateConfig {
	config := Version3CandidateConfig()
	config.algorithmVersion = AlgorithmVersion4
	return config
}

func (c CandidateConfig) UsesCurrentNameVariants() bool {
	return c.algorithmVersion == AlgorithmVersion3 || c.algorithmVersion == AlgorithmVersion4
}

func (c CandidateConfig) Validate() error {
	if c.algorithmVersion != AlgorithmVersion1 && c.algorithmVersion != AlgorithmVersion2 && !c.UsesCurrentNameVariants() {
		return fmt.Errorf("unsupported matching algorithm version %q", c.algorithmVersion)
	}
	if c.nameSimilarityThreshold != version1NameSimilarityThreshold {
		return errors.New("matching name similarity threshold is immutable")
	}
	if c.maxCandidates != version1MaxCandidates {
		return errors.New("matching maximum candidates is immutable")
	}
	return nil
}

func (c CandidateConfig) AlgorithmVersion() string {
	return c.algorithmVersion
}

func (c CandidateConfig) NameSimilarityThreshold() float64 {
	return c.nameSimilarityThreshold
}

func (c CandidateConfig) exceedsNameSimilarityThreshold(score float64) bool {
	return float32(score) > float32(c.nameSimilarityThreshold)
}

func (c CandidateConfig) MaxCandidates() int {
	return c.maxCandidates
}

type NameCandidate struct {
	EntityID         string
	NormalizedName   string
	Similarity       float64
	AlgorithmVersion string
	VariantType      string
	VariantVersion   string
}

type Identifier struct {
	Type         string `json:"type"`
	Value        string `json:"value"`
	Jurisdiction string `json:"jurisdiction"`
	Issuer       string `json:"issuer"`
}

var identifierNamespaceEscaper = strings.NewReplacer("%", "%25", ":", "%3A")

const exactIdentifierCodePrefix = "exact_identifier:"

type Query struct {
	EntityType             string
	Jurisdiction           string
	Names                  []string
	Identifiers            []Identifier
	Dates                  map[string]string
	ConflictingDateOfBirth bool
	HasUnusableIdentifier  bool
	ConflictingNames       bool
}

type NameEvidence struct {
	NormalizedName string
	Similarity     float64
	VariantType    string
	VariantVersion string
}

type CandidateEvidence struct {
	EntityID              string
	EntityType            string
	Names                 []NameEvidence
	Identifiers           []Identifier
	Dates                 map[string][]string
	ExactFullName         bool
	ConflictingBirthDate  bool
	ConflictingEntityType bool
}

type ScoreComponent struct {
	Name           string  `json:"name"`
	Score          float64 `json:"score"`
	Strength       string  `json:"strength,omitempty"`
	Version        string  `json:"version,omitempty"`
	VariantType    string  `json:"variant_type,omitempty"`
	VariantVersion string  `json:"variant_version,omitempty"`
}

type Candidate struct {
	EntityID         string
	Score            float64
	Features         []ScoreComponent
	Conflicts        []string
	Recommendation   string
	AlgorithmVersion string
}

func NormalizeCandidateQuery(query Query) (Query, error) {
	dates, err := normalizeQueryDates(query.Dates)
	if err != nil {
		return Query{}, err
	}
	query.Dates = dates
	identifiers, unusable := normalizeIdentifiers(query.Identifiers)
	query.Identifiers = identifiers
	query.HasUnusableIdentifier = query.HasUnusableIdentifier || unusable
	query.Jurisdiction = strings.TrimSpace(query.Jurisdiction)
	names := make([]string, 0, len(query.Names))
	for _, name := range query.Names {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	query.Names = names
	return query, nil
}

func GenerateCandidates(
	query Query,
	evidence []CandidateEvidence,
	config CandidateConfig,
) ([]Candidate, error) {
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}
	if query.EntityType != "person" && query.EntityType != "organization" {
		return nil, errors.New("matching query entity type must be person or organization")
	}

	query, err := NormalizeCandidateQuery(query)
	if err != nil {
		return nil, err
	}
	queryNames := make(map[string]struct{}, len(query.Names))
	for _, name := range query.Names {
		queryNames[name] = struct{}{}
	}

	legacy := config.AlgorithmVersion() == AlgorithmVersion1
	var queryConflicts []string
	if config.algorithmVersion == AlgorithmVersion4 {
		queryConflicts = config.identifierConflicts(query.Identifiers, "conflicting_query_identifier:")
		if query.ConflictingDateOfBirth {
			queryConflicts = append(queryConflicts, "conflicting_query_date_of_birth")
		}
		if query.HasUnusableIdentifier {
			queryConflicts = append(queryConflicts, "unusable_query_identifier")
		}
		if query.ConflictingNames {
			queryConflicts = append(queryConflicts, "conflicting_query_name_representations")
		}
	}
	candidates := make([]Candidate, 0, len(evidence))
	for _, item := range evidence {
		if strings.TrimSpace(item.EntityID) == "" {
			return nil, errors.New("candidate entity id is required")
		}
		if item.EntityType != query.EntityType {
			continue
		}

		matchedIdentifiers := make(map[string]struct{})
		candidateIdentifiers := item.Identifiers
		if legacy {
			candidateIdentifiers, _ = normalizeIdentifiers(candidateIdentifiers)
		}
		for _, queryIdentifier := range query.Identifiers {
			for _, candidateIdentifier := range candidateIdentifiers {
				if sameIdentifierNamespace(queryIdentifier, candidateIdentifier) &&
					queryIdentifier.Value == candidateIdentifier.Value {
					matchedIdentifiers[config.identifierNamespaceKey(queryIdentifier)] = struct{}{}
				}
			}
		}

		bestOriginalSimilarity := 0.0
		bestVariantSimilarity := 0.0
		bestVariantType, bestVariantVersion := "", ""
		exactName := false
		for _, name := range item.Names {
			normalizedName := name.NormalizedName
			if legacy {
				normalizedName = strings.TrimSpace(normalizedName)
			}
			if strings.TrimSpace(normalizedName) == "" {
				continue
			}
			if math.IsNaN(name.Similarity) || math.IsInf(name.Similarity, 0) ||
				name.Similarity < 0 || name.Similarity > 1 {
				return nil, fmt.Errorf("candidate %s has invalid name similarity", item.EntityID)
			}
			if err := config.validateNameVariant(name.VariantType, name.VariantVersion); err != nil {
				return nil, fmt.Errorf("candidate %s has invalid name variant: %w", item.EntityID, err)
			}
			if name.VariantType == "" {
				if name.Similarity > bestOriginalSimilarity {
					bestOriginalSimilarity = name.Similarity
				}
			} else if name.Similarity > bestVariantSimilarity ||
				(name.Similarity == bestVariantSimilarity &&
					config.prefersNameVariant(name.VariantType, name.VariantVersion, bestVariantType, bestVariantVersion)) {
				bestVariantSimilarity = name.Similarity
				bestVariantType = name.VariantType
				bestVariantVersion = name.VariantVersion
			}
			if name.VariantType == "" {
				if _, ok := queryNames[normalizedName]; ok {
					exactName = true
				}
			}
		}
		variantScore := 0.0
		if config.exceedsNameSimilarityThreshold(bestVariantSimilarity) {
			variantScore = math.Min(bestVariantSimilarity, MaximumWeakNameVariantScore)
		} else {
			bestVariantSimilarity = 0
		}
		bestSimilarity := math.Max(bestOriginalSimilarity, variantScore)

		candidateDates := normalizeCandidateDates(item.Dates, legacy)
		matchingDates := make([]string, 0, len(query.Dates))
		conflicts := make([]string, 0)
		if config.algorithmVersion == AlgorithmVersion4 {
			conflicts = append(conflicts, queryConflicts...)
			conflicts = append(conflicts, config.identifierConflicts(candidateIdentifiers, "conflicting_candidate_identifier:")...)
			if hasUnusableCandidateIdentifier(candidateIdentifiers) {
				conflicts = append(conflicts, "unusable_candidate_identifier")
			}
		}
		for field, queryDate := range query.Dates {
			values := candidateDates[field]
			matched, conflict := false, false
			for _, candidateDate := range values {
				if candidateDate == queryDate {
					matched = true
				} else {
					conflict = true
				}
			}
			if matched {
				matchingDates = append(matchingDates, field)
			}
			if conflict {
				conflicts = append(conflicts, "conflicting_"+field)
			}
		}
		if config.algorithmVersion == AlgorithmVersion4 && item.ConflictingBirthDate {
			conflicts = append(conflicts, "conflicting_date_of_birth")
		}
		if config.algorithmVersion == AlgorithmVersion4 && item.ConflictingEntityType {
			conflicts = append(conflicts, "conflicting_entity_type")
		}

		for _, queryIdentifier := range query.Identifiers {
			conflict := false
			for _, candidateIdentifier := range candidateIdentifiers {
				if !sameIdentifierNamespace(queryIdentifier, candidateIdentifier) {
					continue
				}
				if queryIdentifier.Value != candidateIdentifier.Value {
					conflict = true
				}
			}
			if conflict {
				conflicts = append(conflicts, "conflicting_identifier:"+config.identifierNamespaceKey(queryIdentifier))
			}
		}
		sort.Strings(conflicts)
		conflicts = compactStrings(conflicts)

		if len(matchedIdentifiers) == 0 && !exactName &&
			!config.exceedsNameSimilarityThreshold(bestSimilarity) && len(matchingDates) == 0 {
			continue
		}

		matchedIdentifierKeys := make([]string, 0, len(matchedIdentifiers))
		for key := range matchedIdentifiers {
			matchedIdentifierKeys = append(matchedIdentifierKeys, key)
		}
		sort.Strings(matchedIdentifierKeys)
		sort.Strings(matchingDates)

		features := make([]ScoreComponent, 0, len(matchedIdentifierKeys)+4)
		for _, key := range matchedIdentifierKeys {
			features = append(features, ScoreComponent{Name: exactIdentifierCodePrefix + key, Score: 1})
		}
		if exactName {
			features = append(features, ScoreComponent{Name: "exact_name", Score: 1})
		}
		for _, field := range matchingDates {
			features = append(features, ScoreComponent{Name: "exact_" + field, Score: 0.8})
		}
		if bestOriginalSimilarity > 0 {
			features = append(features, ScoreComponent{Name: "trigram_name_similarity", Score: bestOriginalSimilarity})
		}
		if bestVariantSimilarity > 0 {
			features = append(features, ScoreComponent{
				Name:           "weak_name_variant_similarity",
				Score:          variantScore,
				VariantType:    bestVariantType,
				VariantVersion: bestVariantVersion,
			})
		}

		score := bestSimilarity
		if exactName || len(matchedIdentifierKeys) > 0 {
			score = 1
		} else if len(matchingDates) > 0 && score < 0.8 {
			score = 0.8
		}
		if config.algorithmVersion == AlgorithmVersion4 {
			for index := range features {
				features[index].Strength = "weak"
				features[index].Version = ScoringVersion
			}
			if query.EntityType == "person" && item.ExactFullName && !item.ConflictingEntityType &&
				hasMatchingBirthDate(query, candidateDates) &&
				withinJurisdiction(query.Jurisdiction, candidateIdentifiers) {
				features = append(features, ScoreComponent{
					Name: ExactFullNameAndBirthDate, Score: 0.8, Strength: "strong", Version: ScoringVersion,
				})
			}
		}
		candidates = append(candidates, Candidate{
			EntityID:         item.EntityID,
			Score:            score,
			Features:         features,
			Conflicts:        conflicts,
			Recommendation:   "review",
			AlgorithmVersion: config.AlgorithmVersion(),
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		left, right := candidateRank(candidates[i]), candidateRank(candidates[j])
		if left.identifierCount != right.identifierCount {
			return left.identifierCount > right.identifierCount
		}
		if left.exactName != right.exactName {
			return left.exactName
		}
		if left.exactDate != right.exactDate {
			return left.exactDate
		}
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].EntityID < candidates[j].EntityID
	})
	if len(candidates) > config.MaxCandidates() {
		candidates = candidates[:config.MaxCandidates()]
	}
	return candidates, nil
}

func (c CandidateConfig) validateNameVariant(variantType, variantVersion string) error {
	if variantType == "" {
		if variantVersion != "" {
			return errors.New("variant version is set without a variant type")
		}
		return nil
	}
	if nameVariantPriority(variantType) == unknownNameVariantPriority {
		return fmt.Errorf("unsupported variant type %q", variantType)
	}
	if variantVersion != c.NameVariantVersion() {
		return fmt.Errorf("unsupported variant version %q", variantVersion)
	}
	return nil
}

const unknownNameVariantPriority = 5

func nameVariantPriority(variantType string) int {
	switch variantType {
	case NameVariantTransliteration:
		return 0
	case NameVariantInitials:
		return 1
	case NameVariantTransliteratedInitials:
		return 2
	case NameVariantComponentOrder:
		return 3
	case NameVariantTransliteratedComponentOrder:
		return 4
	default:
		return unknownNameVariantPriority
	}
}

func (c CandidateConfig) prefersNameVariant(leftType, leftVersion, rightType, rightVersion string) bool {
	if leftType == rightType {
		return leftVersion < rightVersion
	}
	if c.AlgorithmVersion() != AlgorithmVersion1 {
		return nameVariantPriority(leftType) < nameVariantPriority(rightType)
	}
	return leftType < rightType
}

type candidateOrdering struct {
	identifierCount int
	exactName       bool
	exactDate       bool
}

func candidateRank(candidate Candidate) candidateOrdering {
	rank := candidateOrdering{identifierCount: 0}
	for _, feature := range candidate.Features {
		switch {
		case strings.HasPrefix(feature.Name, exactIdentifierCodePrefix):
			rank.identifierCount++
		case feature.Name == "exact_name":
			rank.exactName = true
		case strings.HasPrefix(feature.Name, "exact_date_of_birth"),
			strings.HasPrefix(feature.Name, "exact_registration_date"):
			rank.exactDate = true
		}
	}
	return rank
}

func normalizeIdentifiers(identifiers []Identifier) ([]Identifier, bool) {
	normalized := make([]Identifier, 0, len(identifiers))
	unusable := false
	for _, identifier := range identifiers {
		identifier = trimIdentifier(identifier)
		if identifier.Type == "" || identifier.Value == "" {
			unusable = true
			continue
		}
		normalized = append(normalized, identifier)
	}
	sort.Slice(normalized, func(i, j int) bool {
		return identifierKey(normalized[i]) < identifierKey(normalized[j])
	})
	return normalized, unusable
}

func trimIdentifier(identifier Identifier) Identifier {
	identifier.Type = strings.TrimSpace(identifier.Type)
	identifier.Value = strings.TrimSpace(identifier.Value)
	identifier.Jurisdiction = strings.TrimSpace(identifier.Jurisdiction)
	identifier.Issuer = strings.TrimSpace(identifier.Issuer)
	return identifier
}

func hasUnusableCandidateIdentifier(identifiers []Identifier) bool {
	for _, identifier := range identifiers {
		if identifier.Type == "" || identifier.Value == "" || identifier != trimIdentifier(identifier) {
			return true
		}
	}
	return false
}

func normalizeQueryDates(dates map[string]string) (map[string]string, error) {
	normalized := make(map[string]string, len(dates))
	for field, value := range dates {
		field = strings.TrimSpace(field)
		value = strings.TrimSpace(value)
		if field != "date_of_birth" && field != "registration_date" {
			continue
		}
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil || parsed.Format("2006-01-02") != value {
			return nil, fmt.Errorf("matching query %s must be a full ISO date", field)
		}
		if previous, ok := normalized[field]; ok && previous != value {
			return nil, fmt.Errorf("matching query has conflicting values for %s", field)
		}
		normalized[field] = value
	}
	return normalized, nil
}

func normalizeCandidateDates(dates map[string][]string, trimValues bool) map[string][]string {
	normalized := make(map[string][]string, len(dates))
	for field, values := range dates {
		if field != "date_of_birth" && field != "registration_date" {
			continue
		}
		for _, value := range values {
			if trimValues {
				value = strings.TrimSpace(value)
			}
			parsed, err := time.Parse("2006-01-02", value)
			if err == nil && parsed.Format("2006-01-02") == value {
				normalized[field] = append(normalized[field], value)
			}
		}
		sort.Strings(normalized[field])
		normalized[field] = compactStrings(normalized[field])
	}
	return normalized
}

func sameIdentifierNamespace(left, right Identifier) bool {
	return left.Type == right.Type &&
		left.Jurisdiction == right.Jurisdiction &&
		left.Issuer == right.Issuer
}

func identifierKey(identifier Identifier) string {
	return strings.Join([]string{identifier.Type, identifier.Jurisdiction, identifier.Issuer}, ":")
}

func (c CandidateConfig) identifierNamespaceKey(identifier Identifier) string {
	if c.AlgorithmVersion() != AlgorithmVersion1 {
		identifier.Type = identifierNamespaceEscaper.Replace(identifier.Type)
		identifier.Jurisdiction = identifierNamespaceEscaper.Replace(identifier.Jurisdiction)
		identifier.Issuer = identifierNamespaceEscaper.Replace(identifier.Issuer)
	}
	return identifierKey(identifier)
}

func (c CandidateConfig) identifierConflicts(identifiers []Identifier, codePrefix string) []string {
	values := make(map[string]string, len(identifiers))
	var conflicts []string
	for _, identifier := range identifiers {
		key := c.identifierNamespaceKey(identifier)
		if previous, known := values[key]; known && previous != identifier.Value {
			conflicts = append(conflicts, codePrefix+key)
		} else {
			values[key] = identifier.Value
		}
	}
	return conflicts
}

func compactStrings(values []string) []string {
	if len(values) == 0 {
		return values
	}
	compacted := values[:1]
	for _, value := range values[1:] {
		if value != compacted[len(compacted)-1] {
			compacted = append(compacted, value)
		}
	}
	return compacted
}
