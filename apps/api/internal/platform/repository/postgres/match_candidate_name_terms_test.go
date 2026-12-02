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

	first := candidateNameSearchTerms(names, "person")
	second := candidateNameSearchTerms(names, "person")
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
	if variantCount > matching.MaxNameVariantsPerQuery {
		t.Fatalf("variant term count = %d, maximum is %d", variantCount, matching.MaxNameVariantsPerQuery)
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
