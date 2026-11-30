package objectstore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

func newTestArtifactReader(t *testing.T, handler http.HandlerFunc, maxBytes int64) *ArtifactReader {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	reader, err := NewArtifactReader(config.ObjectStore{
		Endpoint: server.URL, Bucket: "graphx-test", Region: "local", AccessKey: "test", SecretKey: "test",
		PathStyle: true, ConnectTimeout: time.Second, ReadTimeout: time.Second, MaxArtifactBytes: maxBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	return reader
}

func TestArtifactReaderVerifiesOriginalBytes(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := io.WriteString(gz, "original compressed content"); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		body      string
		want      string
		encoding  string
		chunked   bool
		truncated bool
		partial   bool
		err       error
	}{
		{name: "json", body: `{"records":[{"a/b":"Example"}]}`, want: `{"records":[{"a/b":"Example"}]}`},
		{name: "csv", body: "name\r\nExample\r\n", want: "name\r\nExample\r\n"},
		{name: "pdf bytes", body: "%PDF-1.7\n\x00\xff", want: "%PDF-1.7\n\x00\xff"},
		{name: "empty", body: "", want: ""},
		{name: "encoded object", body: compressed.String(), want: compressed.String(), encoding: "gzip"},
		{name: "wrong digest", body: "bad", want: "abc", err: evidence.ErrArtifactCorrupt},
		{name: "wrong declared size", body: "abcd", want: "abc", err: evidence.ErrArtifactCorrupt},
		{name: "truncated response", body: "ab", want: "abc", truncated: true, err: evidence.ErrArtifactCorrupt},
		{name: "short chunked body", body: "ab", want: "abc", chunked: true, err: evidence.ErrArtifactCorrupt},
		{name: "oversized chunked body", body: "abcd", want: "abc", chunked: true, err: evidence.ErrArtifactCorrupt},
		{name: "unsolicited partial response", body: "abc", want: "abc", partial: true, err: evidence.ErrArtifactCorrupt},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := newTestArtifactReader(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/graphx-test/legacy/original" {
					t.Errorf("unexpected storage request %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
				w.Header().Set("Content-Encoding", test.encoding)
				switch {
				case test.partial:
					w.Header().Set("Content-Range", "bytes 0-2/6")
					w.Header().Set("Content-Length", "3")
					w.WriteHeader(http.StatusPartialContent)
				case test.chunked:
					w.(http.Flusher).Flush()
				case test.truncated:
					w.Header().Set("Content-Length", fmt.Sprint(len(test.want)))
				default:
					w.Header().Set("Content-Length", fmt.Sprint(len(test.body)))
				}
				_, _ = io.WriteString(w, test.body)
			}, 1024)
			content, err := reader.Read(t.Context(), "legacy/original", int64(len(test.want)), fmt.Sprintf("%x", sha256.Sum256([]byte(test.want))))
			if !errors.Is(err, test.err) {
				t.Fatalf("Read() error = %v, want %v", err, test.err)
			}
			if test.err != nil {
				if content != nil || len(reader.downloads) != 0 {
					t.Fatal("failed verification retained the artifact or its download slot")
				}
				return
			}
			t.Cleanup(func() { _ = content.Close() })
			data, err := io.ReadAll(content)
			if err != nil || string(data) != test.want {
				t.Fatalf("verified bytes = %q, error = %v", data, err)
			}
			path := content.(*verifiedArtifact).Name()
			if err := content.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary artifact exists after close, stat error = %v", err)
			}
		})
	}
}

func TestArtifactReaderDistinguishesStorageFailures(t *testing.T) {
	for _, test := range []struct {
		name, xml, requestID, headerCode string
		want                             error
	}{
		{name: "missing key", xml: "<Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactNotFound},
		{name: "missing key with XML declaration", xml: "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactNotFound},
		{name: "missing key with S3 namespace", xml: "<s3:Error xmlns:s3=\"http://s3.amazonaws.com/doc/2006-03-01/\"><s3:Code>NoSuchK&#101;y</s3:Code></s3:Error>", want: evidence.ErrArtifactNotFound},
		{name: "missing key with XML processing instruction", xml: "<?proxy note?><Error><Code>NoSuchKey</Code></Error><?proxy?>", want: evidence.ErrArtifactNotFound},
		{name: "missing key with spaced attributes and empty detail", xml: "<Error a='a' b = \"b\"><Code>NoSuchKey</Code><Detail /></Error >", want: evidence.ErrArtifactNotFound},
		{name: "missing key with valid numeric reference and CDATA", xml: "<Error><Code>NoSuchKey</Code><Message>&#x1F600;<![CDATA[&#xD800;]]></Message></Error>", want: evidence.ErrArtifactNotFound},
		{name: "missing bucket", xml: "<Error><Code>NoSuchBucket</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "ambiguous 404", requestID: "storage", want: evidence.ErrArtifactUnavailable},
		{name: "conflicting 404", xml: "<Error><Code>NoSuchBucket</Code></Error>", headerCode: "NoSuchKey", want: evidence.ErrArtifactUnavailable},
		{name: "duplicate 404 code", xml: "<Error><Code>NoSuchBucket</Code><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "trailing 404 garbage", xml: "<Error><Code>NoSuchKey</Code></Error>garbage", want: evidence.ErrArtifactUnavailable},
		{name: "trailing XML declaration", xml: "<Error><Code>NoSuchKey</Code></Error><?xml version=\"1.0\"?>", want: evidence.ErrArtifactUnavailable},
		{name: "XML declaration inside root", xml: "<Error><?xml version=\"1.0\"?><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "XML declaration after comment", xml: "<!-- before declaration --><?xml version=\"1.0\"?><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "reserved uppercase XML declaration", xml: "<?XML version=\"1.0\"?><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "XML declaration without version", xml: "<?xml encoding=\"UTF-8\"?><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "CDATA outside XML root", xml: "<Error><Code>NoSuchKey</Code></Error><![CDATA[ ]]>", want: evidence.ErrArtifactUnavailable},
		{name: "character reference outside XML root", xml: "&#32;<Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "undefined namespace prefix", xml: "<bad:Error><bad:Code>NoSuchKey</bad:Code></bad:Error>", want: evidence.ErrArtifactUnavailable},
		{name: "undefined attribute namespace prefix", xml: "<Error bad:attr='value'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid binding for reserved XML prefix", xml: "<Error xmlns:xml='urn:foreign'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid XML namespace URI", xml: "<Error xmlns:p='urn:bad namespace' p:attr='value'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "malformed processing instruction", xml: "<?proxy!?><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "foreign namespace on code", xml: "<Error><Code xmlns=\"urn:foreign\">NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "duplicate XML attributes", xml: "<Error x='a' x='b'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "missing whitespace between attributes", xml: "<Error a='a'b='b'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "empty local attribute name", xml: "<Error x:='a'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid local attribute name", xml: "<Error xmlns:x='urn:example' x:1='a'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "empty local element name", xml: "<Error><Code>NoSuchKey</Code><bad: /></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid XML comment character", xml: "<!--\x01--><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid XML comment encoding", xml: "<!--\xff--><Error><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "invalid surrogate reference", xml: "<Error><Code>NoSuchKey</Code><Message>&#xD800;</Message></Error>", want: evidence.ErrArtifactUnavailable},
		{name: "out of range attribute reference", xml: "<Error a='&#4294967361;'><Code>NoSuchKey</Code></Error>", want: evidence.ErrArtifactUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			reader := newTestArtifactReader(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("X-Amz-Request-Id", test.requestID)
				if test.headerCode != "" {
					w.Header().Set("X-Minio-Error-Code", test.headerCode)
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, test.xml)
			}, 1024)
			content, err := reader.Read(t.Context(), "artifacts/v1/example", 0, fmt.Sprintf("%x", sha256.Sum256(nil)))
			if content != nil || !errors.Is(err, test.want) {
				t.Fatalf("Read() = %v, %v, want %v", content, err, test.want)
			}
			if count := requests.Load(); count != 1 {
				t.Fatalf("retried a definitive S3 response %d times", count)
			}
		})
	}
}

func TestArtifactReaderRetriesHTTP400ByS3Code(t *testing.T) {
	const original = "source"
	const retryable = "<Error><Code>RequestTimeout</Code></Error>"
	for _, test := range []struct {
		name, body string
		codes      []string
		wantRetry  bool
	}{
		{name: "request timeout", body: retryable, wantRetry: true},
		{name: "matching timeout header", body: retryable, codes: []string{"RequestTimeout"}, wantRetry: true},
		{name: "invalid request", body: "<Error><Code>InvalidRequest</Code></Error>"},
		{name: "malformed request timeout", body: retryable + "&#32;"},
		{name: "invalid numeric reference in timeout", body: "<Error><Code>RequestTimeout</Code><Message>&#xD800;</Message></Error>"},
		{name: "oversized error", body: retryable + strings.Repeat(" ", 32*1024)},
		{name: "bare timeout header", codes: []string{"RequestTimeout"}},
		{name: "timeout header on oversized error", body: retryable + strings.Repeat(" ", 32*1024), codes: []string{"RequestTimeout"}},
		{name: "timeout header on invalid request", body: "<Error><Code>InvalidRequest</Code></Error>", codes: []string{"RequestTimeout"}},
		{name: "conflicting timeout header", body: retryable, codes: []string{"InvalidRequest"}},
		{name: "duplicate timeout headers", body: retryable, codes: []string{"RequestTimeout", "RequestTimeout"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			reader := newTestArtifactReader(t, func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					for _, code := range test.codes {
						w.Header().Add("X-Minio-Error-Code", code)
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, test.body)
					return
				}
				w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
				_, _ = io.WriteString(w, original)
			}, 1024)
			reader.readTimeout = 5 * time.Second
			content, err := reader.Read(t.Context(), "artifact", int64(len(original)), fmt.Sprintf("%x", sha256.Sum256([]byte(original))))
			if !test.wantRetry {
				if content != nil || !errors.Is(err, evidence.ErrArtifactUnavailable) || requests.Load() != 1 {
					t.Fatalf("Read() = %v, %v after %d requests, want unavailable after one request", content, err, requests.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer content.Close()
			data, err := io.ReadAll(content)
			if err != nil || string(data) != original || requests.Load() != 2 {
				t.Fatalf("Read() = %q, %v after %d requests, want verified original after retry", data, err, requests.Load())
			}
		})
	}
}

func TestArtifactReaderDoesNotDrainFailedResponses(t *testing.T) {
	for name, status := range map[string]int{"invalid metadata": http.StatusOK, "service failure": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			reader := newTestArtifactReader(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Last-Modified", "invalid")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "a")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}, 1)
			reader.readTimeout = 5 * time.Second
			start := time.Now()
			content, err := reader.Read(t.Context(), "artifact", 1, fmt.Sprintf("%x", sha256.Sum256([]byte("a"))))
			if content != nil || !errors.Is(err, evidence.ErrArtifactUnavailable) {
				t.Fatalf("Read() = %v, %v", content, err)
			}
			if time.Since(start) >= 3*time.Second {
				t.Fatal("reader waited for the failed response body")
			}
		})
	}
}

func TestArtifactReaderLimitsPendingDownloads(t *testing.T) {
	reader := newTestArtifactReader(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", "0")
	}, 1)
	checksum := fmt.Sprintf("%x", sha256.Sum256(nil))
	if _, err := reader.Read(t.Context(), "artifact", 2, checksum); !errors.Is(err, evidence.ErrArtifactTooLarge) {
		t.Fatalf("oversized artifact error = %v", err)
	}
	open := make([]io.ReadCloser, 0, maxArtifactDownloads)
	for range maxArtifactDownloads {
		content, err := reader.Read(t.Context(), "artifact", 0, checksum)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, content)
		t.Cleanup(func() { _ = content.Close() })
	}
	if _, err := reader.Read(t.Context(), "artifact", 0, checksum); !errors.Is(err, evidence.ErrArtifactBusy) {
		t.Fatalf("concurrent download error = %v", err)
	}
	if err := open[0].Close(); err != nil {
		t.Fatal(err)
	}
	content, err := reader.Read(t.Context(), "artifact", 0, checksum)
	if err != nil {
		t.Fatalf("closed download did not release its slot: %v", err)
	}
	if err := content.Close(); err != nil {
		t.Fatal(err)
	}
}
