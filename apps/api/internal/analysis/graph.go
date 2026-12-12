package analysis

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
)

const (
	DefaultLimit = 50
	MaxLimit     = 100
	DefaultDepth = 2
	MaxDepth     = 5
)

type Reader interface {
	ReadGraph(context.Context, uuid.UUID, int, int) (Graph, error)
	ReadRelationship(context.Context, uuid.UUID, *uuid.UUID, int) (Relationship, error)
}

type Entity struct {
	ID                        uuid.UUID
	Type, DisplayName, Status string
}

type Evidence struct {
	ClaimID    uuid.UUID
	SourceCode string
	Excerpt    *string
}

type Node struct {
	Entity   Entity
	Root     bool
	Depth    int
	Evidence []Evidence
}

type Relationship struct {
	ID, ProjectionClaimID  uuid.UUID
	Source, Target         Entity
	Type                   string
	SourceRole, TargetRole *string
	Share                  *float64
	ShareExact             *string
	Temporal               evidence.Temporal
	Evidence               []Evidence
	HasDatedEvidence       bool
}

type Graph struct {
	Version            int
	GeneratedAt        time.Time
	Nodes              []Node
	Relationships      []Relationship
	Incomplete         bool
	UnavailableSources []string
}

type Link struct {
	Key, Type, Rule, Version, Explanation string
	Source, Target                        uuid.UUID
	RelationshipIDs                       []uuid.UUID
	Evidence                              []Evidence
	Limitations                           []string
}

func Links(relationships []Relationship, limit int, includeDerived, includeHypotheses bool) (derived, hypotheses []Link, truncated bool) {
	if !includeDerived && !includeHypotheses {
		return
	}
	byOrganization := make(map[uuid.UUID][]Relationship)
	for _, right := range relationships {
		for _, left := range byOrganization[right.Target.ID] {
			source, target := left.Source.ID, right.Source.ID
			if bytes.Compare(source[:], target[:]) > 0 {
				source, target = target, source
			}
			link := Link{
				Source: source, Target: target, Version: "1",
				RelationshipIDs: []uuid.UUID{left.ID, right.ID},
				Evidence:        []Evidence{left.Evidence[0], right.Evidence[0]},
			}
			if includeDerived {
				fact := link
				fact.Type, fact.Rule = "shared_organization", "shared_organization"
				fact.Key = linkKey(fact, right.Target.ID)
				fact.Explanation = "У обеих персон есть подтверждённая роль в одной организации."
				if len(derived) < limit {
					derived = append(derived, fact)
				} else {
					truncated = true
				}
			}
			if includeHypotheses && (!left.HasDatedEvidence || !right.HasDatedEvidence) {
				link.Type, link.Rule = "possible_role_overlap", "undated_roles"
				link.Key = linkKey(link, right.Target.ID)
				link.Explanation = "Роли в общей организации могли пересекаться во времени."
				link.Limitations = []string{"Для как минимум одной роли отсутствуют датированные основания. Совпадение периодов не подтверждено."}
				if len(hypotheses) < limit {
					hypotheses = append(hypotheses, link)
				} else {
					truncated = true
				}
			}
		}
		byOrganization[right.Target.ID] = append(byOrganization[right.Target.ID], right)
	}
	return
}

func linkKey(link Link, organization uuid.UUID) string {
	return fmt.Sprintf("%s:%s:%s:%s:%s", link.Rule, link.Version, organization, link.Source, link.Target)
}
