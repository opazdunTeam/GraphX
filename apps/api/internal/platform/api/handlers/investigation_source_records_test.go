package handlers

import (
	"testing"

	"github.com/google/uuid"
)

func TestParseOfficerTypeConfirmation(t *testing.T) {
	const claim = "10000000-0000-4000-8000-000000000022"
	cases := []struct {
		name, body string
		valid      bool
	}{
		{"legacy text", `{"entity_type":"person","reason":" Biography "}`, true},
		{"record without commentary", `{"entity_type":"person","basis_claim_id":"` + claim + `"}`, true},
		{"external with commentary", `{"entity_type":"organization","basis_url":"https://example.test/a#section","reason":"About page"}`, true},
		{"missing basis", `{"entity_type":"person"}`, false},
		{"both bases", `{"entity_type":"person","basis_claim_id":"` + claim + `","basis_url":"https://example.test/a"}`, false},
		{"invalid UUID", `{"entity_type":"person","basis_claim_id":"` + "urn:uuid:" + claim + `"}`, false},
		{"missing type", `{"basis_claim_id":"` + claim + `"}`, false},
		{"whitespace reason", `{"entity_type":"person","reason":"\u00a0"}`, false},
		{"explicit null reason", `{"entity_type":"person","reason":null,"basis_claim_id":"` + claim + `"}`, false},
		{"unknown key", `{"entity_type":"person","basis_claim_id":"` + claim + `","note":"ignored"}`, false},
		{"duplicate key", `{"entity_type":"person","basis_url":"https://example.test/a","basis_url":"https://example.test/b"}`, false},
		{"HTTP URL", `{"entity_type":"person","basis_url":"http://example.test/a"}`, false},
		{"URL with user information", `{"entity_type":"person","basis_url":"https://name:password@example.test/a"}`, false},
		{"URL with backslash", `{"entity_type":"person","basis_url":"https://example.test/a\\b"}`, false},
		{"unusable port", `{"entity_type":"person","basis_url":"https://example.test:65536/a"}`, false},
		{"invalid numeric host", `{"entity_type":"person","basis_url":"https://999.1/a"}`, false},
		{"invalid international domain", `{"entity_type":"person","basis_url":"https://xn--a.example/a"}`, false},
		{"invalid bidirectional domain", `{"entity_type":"person","basis_url":"https://xn--a-zhc.example/a"}`, false},
		{"browser-compatible domain with consecutive hyphens", `{"entity_type":"person","basis_url":"https://ab--cd.example/a"}`, true},
		{"invalid query escape", `{"entity_type":"person","basis_url":"https://example.test/?q=%zz"}`, false},
		{"multiple fragment delimiters", `{"entity_type":"person","basis_url":"https://example.test/a#one#two"}`, false},
		{"control in address", `{"entity_type":"person","basis_url":"https://example.test/a\u0085b"}`, false},
		{"valid port and query escape", `{"entity_type":"person","basis_url":"https://example.test:65535/?q=%20"}`, true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseOfficerTypeConfirmation([]byte(tt.body))
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%t, got %v", tt.valid, err)
			}
		})
	}
	parsed, err := parseOfficerTypeConfirmation([]byte(`{"entity_type":"person","basis_claim_id":"` + claim + `","reason":" Original "}`))
	if err != nil || parsed.EntityType != "person" || parsed.ClaimID == nil ||
		*parsed.ClaimID != uuid.MustParse(claim) || parsed.URL != nil ||
		parsed.Reason == nil || *parsed.Reason != "Original" {
		t.Fatalf("unexpected parsed confirmation: %+v, %v", parsed, err)
	}
}
