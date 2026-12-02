package postgres

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

func TestCandidateNameSearchTermsBoundsAndOrdersVariants(t *testing.T) {
	names := make([]string, 10)
	for index := range names {
		names[index] = fmt.Sprintf("Иванов Иван %02d", index)
	}
	names = append(names, names[0], "  "+names[1]+"  ")

	config := matching.CurrentCandidateConfig()
	first := candidateNameSearchTerms(names, names, "person", config)
	second := candidateNameSearchTerms(names, names, "person", config)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated term generation differs:\nfirst: %#v\nsecond: %#v", first, second)
	}

	var originalCount, variantCount int
	for _, term := range first {
		if term.variantType == "" {
			originalCount++
			if term.variantVersion != "" {
				t.Fatalf("original term has a variant version: %#v", term)
			}
			continue
		}
		variantCount++
		if term.variantVersion != matching.NameVariantVersion {
			t.Fatalf("variant term version = %q, want %q", term.variantVersion, matching.NameVariantVersion)
		}
	}
	if originalCount != 10 {
		t.Fatalf("original term count = %d, want 10", originalCount)
	}
	if variantCount != matching.MaxNameVariantsPerQuery {
		t.Fatalf("variant term count = %d, want %d", variantCount, matching.MaxNameVariantsPerQuery)
	}
	for _, name := range names[:10] {
		expected := matching.GenerateNameVariants(name, "person")[0]
		found := false
		for _, term := range first {
			if term.value == expected.Value &&
				term.variantType == expected.Type &&
				term.variantVersion == expected.Version {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("search terms omit the first deterministic variant for %q", name)
		}
	}
}

func TestCandidateNameSearchTermsKeepKnownAliasesAsOriginals(t *testing.T) {
	names := []string{"иванов иван", "ivanov ivan"}
	terms := candidateNameSearchTerms(names, names, "person", matching.CurrentCandidateConfig())
	for _, name := range names {
		matches := 0
		for _, term := range terms {
			if term.value != name {
				continue
			}
			matches++
			if term.variantType != "" || term.variantVersion != "" {
				t.Errorf("known name appears as a variant: %#v", term)
			}
		}
		if matches != 1 {
			t.Errorf("%q occurs %d times, want one", name, matches)
		}
	}
}

func TestCandidateNameSearchTermsDeduplicateEquivalentInputsBeforeLimit(t *testing.T) {
	config := matching.CurrentCandidateConfig()
	normalizedNames := []string{"aaaaa smith", "strasse holding", "zhukov"}
	rawNames := []string{"STRASSE HOLDING", "STRAẞE HOLDING", "zhukov"}
	for mask := range 32 {
		name := []byte("aaaaa smith")
		for index := range 5 {
			if mask&(1<<index) != 0 {
				name[index] = 'A'
			}
		}
		rawNames = append(rawNames, string(name))
	}

	want := candidateNameSearchTerms(normalizedNames, []string{"aaaaa smith", "STRASSE HOLDING", "STRAẞE HOLDING", "zhukov"}, "person", config)
	got := candidateNameSearchTerms(normalizedNames, rawNames, "person", config)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("equivalent raw spellings changed terms: got %#v, want %#v", got, want)
	}
	for _, value := range []string{"жуков", "страссе холдинг"} {
		found := false
		for _, term := range got {
			if term.value == value && term.variantType == matching.NameVariantTransliteration {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing transliteration %q", value)
		}
	}
}
