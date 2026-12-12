package analysis

import (
	"testing"

	"github.com/google/uuid"
)

func TestLinksUseConfirmedRolesInTheSameOrganization(t *testing.T) {
	organization, otherOrganization := Entity{ID: uuid.New()}, Entity{ID: uuid.New()}
	role := func(target Entity, dated bool) Relationship {
		return Relationship{
			ID: uuid.New(), Source: Entity{ID: uuid.New()}, Target: target, HasDatedEvidence: dated,
			Evidence: []Evidence{{ClaimID: uuid.New()}},
		}
	}
	left, right, undated := role(organization, true), role(organization, true), role(organization, false)
	unrelated := role(otherOrganization, false)

	derived, hypotheses, truncated := Links([]Relationship{left, right, unrelated}, 3, true, true)
	if len(derived) != 1 || len(hypotheses) != 0 || truncated {
		t.Fatalf("pairs with dated grounds = %v, %v, %t", derived, hypotheses, truncated)
	}
	stable, _, _ := Links([]Relationship{right, left}, 3, true, false)
	if len(stable) != 1 || stable[0].Key != derived[0].Key {
		t.Fatalf("derived key depends on observation order: %v vs %v", stable, derived)
	}

	derived, hypotheses, truncated = Links([]Relationship{left, right, undated}, 1, true, true)
	if len(derived) != 1 || len(hypotheses) != 1 || !truncated || len(hypotheses[0].Limitations) == 0 ||
		hypotheses[0].Evidence[1].ClaimID != undated.Evidence[0].ClaimID {
		t.Fatalf("bounded analytical links = %v, %v, %t", derived, hypotheses, truncated)
	}
}
