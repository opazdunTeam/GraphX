package matching

import "testing"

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
