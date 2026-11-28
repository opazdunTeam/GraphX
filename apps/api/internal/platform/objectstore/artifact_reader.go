package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

type ArtifactReader struct {
	client      *minio.Core
	transport   *http.Transport
	bucket      string
	readTimeout time.Duration
	maxBytes    int64
	downloads   chan struct{}
}

const maxArtifactDownloads = 4

func NewArtifactReader(cfg config.ObjectStore) (*ArtifactReader, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Host == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || (endpoint.Path != "" && endpoint.Path != "/") ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("invalid object storage endpoint")
	}
	if strings.TrimSpace(cfg.Bucket) == "" ||
		strings.TrimSpace(cfg.AccessKey) == "" ||
		strings.TrimSpace(cfg.SecretKey) == "" ||
		strings.TrimSpace(cfg.Region) == "" {
		return nil, errors.New("object storage bucket, credentials and region are required")
	}
	if cfg.ConnectTimeout <= 0 || cfg.ReadTimeout <= 0 {
		return nil, errors.New("object storage timeouts must be positive")
	}
	if cfg.MaxArtifactBytes <= 0 {
		return nil, errors.New("artifact size limit must be positive")
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   cfg.ConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   cfg.ConnectTimeout,
		ResponseHeaderTimeout: cfg.ReadTimeout,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
	}
	bucketLookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		bucketLookup = minio.BucketLookupPath
	}
	client, err := minio.NewCore(endpoint.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       endpoint.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: bucketLookup,
		Transport:    artifactTransport{transport},
		MaxRetries:   2,
	})
	if err != nil {
		transport.CloseIdleConnections()
		return nil, fmt.Errorf("initialize artifact object storage client: %w", err)
	}
	return &ArtifactReader{
		client:      client,
		transport:   transport,
		bucket:      cfg.Bucket,
		readTimeout: cfg.ReadTimeout,
		maxBytes:    cfg.MaxArtifactBytes,
		downloads:   make(chan struct{}, maxArtifactDownloads),
	}, nil
}

func (r *ArtifactReader) Read(
	ctx context.Context,
	objectKey string,
	expectedSize int64,
	expectedSHA256 string,
) (io.ReadCloser, error) {
	if strings.TrimSpace(objectKey) == "" || expectedSize < 0 ||
		len(expectedSHA256) != 64 {
		return nil, evidence.ErrArtifactCorrupt
	}
	if expectedSize > r.maxBytes {
		return nil, evidence.ErrArtifactTooLarge
	}

	select {
	case r.downloads <- struct{}{}:
	default:
		return nil, evidence.ErrArtifactBusy
	}
	handedOff := false
	defer func() {
		if !handedOff {
			<-r.downloads
		}
	}()

	readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
	defer cancel()
	readCtx, abort := context.WithCancelCause(readCtx)
	defer abort(nil)
	readCtx = context.WithValue(readCtx, artifactRequestKey{}, artifactRequest{
		size: expectedSize, abort: abort,
	})

	object, stat, headers, err := r.client.GetObject(readCtx, r.bucket, objectKey, minio.GetObjectOptions{})
	if err != nil {
		cause := context.Cause(readCtx)
		if errors.Is(cause, evidence.ErrArtifactNotFound) {
			return nil, evidence.ErrArtifactNotFound
		}
		if errors.Is(cause, evidence.ErrArtifactCorrupt) {
			return nil, evidence.ErrArtifactCorrupt
		}
		return nil, evidence.ErrArtifactUnavailable
	}
	defer object.Close()
	if headers.Get("Content-Range") != "" || (stat.Size >= 0 && stat.Size != expectedSize) {
		return nil, evidence.ErrArtifactCorrupt
	}

	file, err := openArtifactSpool()
	if err != nil {
		return nil, evidence.ErrArtifactUnavailable
	}
	defer func() {
		if !handedOff {
			_ = file.Close()
		}
	}()

	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(object, expectedSize))
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, evidence.ErrArtifactCorrupt
	}
	if err != nil {
		return nil, evidence.ErrArtifactUnavailable
	}
	if size != expectedSize {
		return nil, evidence.ErrArtifactCorrupt
	}

	var extra [1]byte
	_, err = io.ReadFull(object, extra[:])
	if err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, evidence.ErrArtifactCorrupt
	}
	if !errors.Is(err, io.EOF) {
		return nil, evidence.ErrArtifactUnavailable
	}
	if hex.EncodeToString(hash.Sum(nil)) != expectedSHA256 {
		return nil, evidence.ErrArtifactCorrupt
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, evidence.ErrArtifactUnavailable
	}
	handedOff = true
	return &verifiedArtifact{
		File: file,
		cleanup: sync.OnceValue(func() error {
			defer func() { <-r.downloads }()
			return file.Close()
		}),
	}, nil
}

type verifiedArtifact struct {
	*os.File
	cleanup func() error
}

func (artifact *verifiedArtifact) Close() error {
	return artifact.cleanup()
}

func (r *ArtifactReader) Close() {
	r.transport.CloseIdleConnections()
}

type artifactTransport struct {
	*http.Transport
}

type artifactRequestKey struct{}

type artifactRequest struct {
	size  int64
	abort context.CancelCauseFunc
}

type limitedObjectBody struct {
	io.Reader
	io.Closer
}

func (transport artifactTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := transport.Transport.RoundTrip(req)
	artifact, artifactGET := req.Context().Value(artifactRequestKey{}).(artifactRequest)
	if err != nil || !artifactGET {
		return res, err
	}
	reject := func(err error) (*http.Response, error) {
		artifact.abort(err)
		_ = res.Body.Close()
		return nil, err
	}
	switch res.StatusCode {
	case http.StatusOK:
		if res.ContentLength >= 0 && res.ContentLength != artifact.size {
			return reject(evidence.ErrArtifactCorrupt)
		}
		if _, err := minio.ToObjectInfo("", "", res.Header); err != nil {
			return reject(evidence.ErrArtifactUnavailable)
		}
		limit := artifact.size
		if limit < math.MaxInt64 {
			limit++
		}
		res.Body = limitedObjectBody{io.LimitReader(res.Body, limit), res.Body}
	case http.StatusPartialContent:
		return reject(evidence.ErrArtifactCorrupt)
	case http.StatusNotFound:
		_, code := readS3Failure(res)
		if code == "NoSuchKey" || code == "NoSuchObject" {
			return reject(evidence.ErrArtifactNotFound)
		}
		return reject(evidence.ErrArtifactUnavailable)
	case http.StatusBadRequest:
		body, _ := readS3Failure(res)
		_ = res.Body.Close()
		res.Header.Del("X-Minio-Error-Code")
		res.Body = io.NopCloser(bytes.NewReader(body))
	default:
		_ = res.Body.Close()
		res.Body = http.NoBody
	}
	return res, nil
}

func readS3Failure(response *http.Response) ([]byte, string) {
	const maxErrorBytes = 32 * 1024
	data, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes+1))
	if err != nil || len(data) > maxErrorBytes {
		return nil, ""
	}
	code := s3FailureCode(data)
	reported := response.Header.Values("X-Minio-Error-Code")
	if code == "" || len(reported) > 1 || (len(reported) == 1 && reported[0] != code) {
		return nil, ""
	}
	return data, code
}

const (
	s3XMLName       = `[A-Za-z_][A-Za-z0-9_.-]*`
	s3XMLQName      = `(?:` + s3XMLName + `:)?` + s3XMLName
	s3XMLWhitespace = `[ \t\r\n]`
)

var (
	s3XMLDeclaration = regexp.MustCompile(`^version[ \t\r\n]*=[ \t\r\n]*(?:"1\.0"|'1\.0')(?:[ \t\r\n]+encoding[ \t\r\n]*=[ \t\r\n]*(?:"(?i:UTF-8)"|'(?i:UTF-8)'))?(?:[ \t\r\n]+standalone[ \t\r\n]*=[ \t\r\n]*(?:"(?:yes|no)"|'(?:yes|no)'))?[ \t\r\n]*$`)
	s3XMLStartTag    = regexp.MustCompile(`^<` + s3XMLQName + `(?:` + s3XMLWhitespace + `+` + s3XMLQName + s3XMLWhitespace + `*=` + s3XMLWhitespace + `*(?:"[^"<]*"|'[^'<]*'))*` + s3XMLWhitespace + `*/?>$`)
	s3XMLEndTag      = regexp.MustCompile(`^</` + s3XMLQName + s3XMLWhitespace + `*>$`)
	s3XMLReference   = regexp.MustCompile(`&#(?:[0-9]+|x[0-9A-Fa-f]+);`)
)

func s3FailureCode(body []byte) string {
	document := bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(document) || bytes.IndexFunc(document, invalidXMLCharacter) >= 0 {
		return ""
	}
	decoder := xml.NewDecoder(bytes.NewReader(document))
	const s3Namespace = "http://s3.amazonaws.com/doc/2006-03-01/"
	const xmlWhitespace = " \t\r\n"
	var code strings.Builder
	var rootSeen, codeSeen, inCode bool
	var namespace string
	depth := 0
	for {
		offset := decoder.InputOffset()
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return code.String()
		}
		if err != nil {
			return ""
		}
		raw := document[offset:decoder.InputOffset()]
		switch token := token.(type) {
		case xml.StartElement:
			if inCode || !s3XMLStartTag.Match(raw) || !validXMLReferences(raw) || !validXMLAttributes(token.Attr) ||
				(token.Name.Space != "" && token.Name.Space != s3Namespace) {
				return ""
			}
			if depth == 0 {
				if rootSeen || token.Name.Local != "Error" {
					return ""
				}
				rootSeen, namespace = true, token.Name.Space
			} else if depth == 1 && token.Name.Local == "Code" {
				if codeSeen || token.Name.Space != namespace {
					return ""
				}
				codeSeen, inCode = true, true
			}
			depth++
		case xml.EndElement:
			if len(raw) != 0 && !s3XMLEndTag.Match(raw) {
				return ""
			}
			inCode = false
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.Trim(raw, xmlWhitespace)) != 0 {
				return ""
			}
			if !bytes.HasPrefix(raw, []byte("<![CDATA[")) && !validXMLReferences(raw) {
				return ""
			}
			if inCode {
				code.Write(token)
			}
		case xml.ProcInst:
			if strings.EqualFold(token.Target, "xml") {
				if offset != 0 || token.Target != "xml" || !s3XMLDeclaration.Match(token.Inst) {
					return ""
				}
				continue
			}
			data := raw[2+len(token.Target) : len(raw)-2]
			if len(data) != 0 && !strings.ContainsRune(xmlWhitespace, rune(data[0])) {
				return ""
			}
		case xml.Comment:
		default:
			return ""
		}
	}
}

func invalidXMLCharacter(r rune) bool {
	return (r < ' ' && r != '\t' && r != '\r' && r != '\n') || r == 0xfffe || r == 0xffff
}

func validXMLReferences(raw []byte) bool {
	for _, reference := range s3XMLReference.FindAll(raw, -1) {
		digits, base := reference[2:len(reference)-1], 10
		if digits[0] == 'x' {
			digits, base = digits[1:], 16
		}
		value, err := strconv.ParseUint(string(digits), base, 32)
		if err != nil || value > utf8.MaxRune || !utf8.ValidRune(rune(value)) || invalidXMLCharacter(rune(value)) {
			return false
		}
	}
	return true
}

func validXMLAttributes(attributes []xml.Attr) bool {
	const xmlNamespace = "http://www.w3.org/XML/1998/namespace"
	const xmlnsNamespace = "http://www.w3.org/2000/xmlns/"
	seen := make(map[xml.Name]struct{}, len(attributes))
	for _, attribute := range attributes {
		if _, duplicate := seen[attribute.Name]; duplicate {
			return false
		}
		seen[attribute.Name] = struct{}{}
		switch {
		case attribute.Name.Space == "xmlns":
			if attribute.Name.Local == "xmlns" || !validXMLNamespaceURI(attribute.Value) || attribute.Value == xmlnsNamespace ||
				(attribute.Name.Local == "xml") != (attribute.Value == xmlNamespace) {
				return false
			}
		case attribute.Name.Space == "" && attribute.Name.Local == "xmlns":
			if (attribute.Value != "" && !validXMLNamespaceURI(attribute.Value)) ||
				attribute.Value == xmlNamespace || attribute.Value == xmlnsNamespace {
				return false
			}
		case attribute.Name.Space != "":
			if !strings.ContainsRune(attribute.Name.Space, ':') {
				return false
			}
		}
	}
	return true
}

func validXMLNamespaceURI(value string) bool {
	uri, err := url.Parse(value)
	return err == nil && uri.IsAbs() && !strings.ContainsAny(value, " \t\r\n")
}
