package postgres

import "testing"

func TestSafeArtifactMediaType(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"text/csv; charset=UTF-8", "text/csv; charset=UTF-8"},
		{"text/csv; broken", "text/csv"},
		{"text/csv; boundary=\"x\x01y\"", "text/csv"},
		{"application/pdf\r\nX-Surprise: value", "application/octet-stream"},
		{"application/*", "application/octet-stream"},
	} {
		if got := safeArtifactMediaType(test.input); got != test.want {
			t.Errorf("media type for %q = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestPublicSourceURI(t *testing.T) {
	if uri := publicSourceURI(nil); uri != nil {
		t.Fatalf("missing source URI became %q", *uri)
	}
	for _, test := range []struct{ input, want string }{
		{"https://example.test/a b?#", "https://example.test/a%20b"},
		{"https://user:example@example.test/source", ""},
		{"https://example.test/source?session=example", ""},
		{"https://example.test/source#fragment", ""},
		{"https://example.test:65536/source", ""},
	} {
		got := publicSourceURI(&test.input)
		if (test.want == "" && got != nil) || (test.want != "" && (got == nil || *got != test.want)) {
			t.Errorf("unexpected public URI for %q, want %q", test.input, test.want)
		}
	}
}
