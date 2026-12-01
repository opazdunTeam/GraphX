package matching

import (
	"errors"
	"fmt"
)

const (
	AlgorithmVersion1               = "entity-resolution/1"
	version1NameSimilarityThreshold = 0.3
	version1MaxCandidates           = 50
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

func (c CandidateConfig) Validate() error {
	if c.algorithmVersion != AlgorithmVersion1 {
		return fmt.Errorf("unsupported matching algorithm version %q", c.algorithmVersion)
	}
	if c.nameSimilarityThreshold != version1NameSimilarityThreshold {
		return errors.New("entity-resolution/1 name similarity threshold is immutable")
	}
	if c.maxCandidates != version1MaxCandidates {
		return errors.New("entity-resolution/1 maximum candidates is immutable")
	}
	return nil
}

func (c CandidateConfig) AlgorithmVersion() string {
	return c.algorithmVersion
}

func (c CandidateConfig) NameSimilarityThreshold() float64 {
	return c.nameSimilarityThreshold
}

func (c CandidateConfig) MaxCandidates() int {
	return c.maxCandidates
}

type NameCandidate struct {
	EntityID         string
	NormalizedName   string
	Similarity       float64
	AlgorithmVersion string
}
