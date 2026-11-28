package objectstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

type ArtifactReader struct {
	client      *minio.Client
	transport   *http.Transport
	bucket      string
	readTimeout time.Duration
	maxBytes    int64
}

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

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   cfg.ConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   cfg.ConnectTimeout,
		ResponseHeaderTimeout: cfg.ReadTimeout,
		IdleConnTimeout:       90 * time.Second,
	}
	bucketLookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		bucketLookup = minio.BucketLookupPath
	}
	client, err := minio.New(endpoint.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       endpoint.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: bucketLookup,
		Transport:    transport,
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
	}, nil
}

func (r *ArtifactReader) Read(
	ctx context.Context,
	objectKey string,
	expectedSize int64,
	expectedSHA256 string,
) ([]byte, error) {
	if strings.TrimSpace(objectKey) == "" || expectedSize < 0 ||
		len(expectedSHA256) != 64 || r.maxBytes < 1 {
		return nil, evidence.ErrArtifactUnavailable
	}
	for _, character := range expectedSHA256 {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') {
			return nil, evidence.ErrArtifactCorrupt
		}
	}
	if expectedSize > r.maxBytes {
		return nil, evidence.ErrArtifactCorrupt
	}

	readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
	defer cancel()

	stat, err := r.client.StatObject(readCtx, r.bucket, objectKey, minio.StatObjectOptions{})
	if err != nil {
		if isMissingArtifactObject(err) {
			return nil, evidence.ErrArtifactNotFound
		}
		return nil, evidence.ErrArtifactUnavailable
	}
	if stat.Size != expectedSize {
		return nil, evidence.ErrArtifactCorrupt
	}

	object, err := r.client.GetObject(readCtx, r.bucket, objectKey, minio.GetObjectOptions{})
	if err != nil {
		if isMissingArtifactObject(err) {
			return nil, evidence.ErrArtifactNotFound
		}
		return nil, evidence.ErrArtifactUnavailable
	}
	defer object.Close()

	data, err := io.ReadAll(io.LimitReader(object, expectedSize+1))
	if err != nil {
		if isMissingArtifactObject(err) {
			return nil, evidence.ErrArtifactNotFound
		}
		return nil, evidence.ErrArtifactUnavailable
	}
	if int64(len(data)) != expectedSize {
		return nil, evidence.ErrArtifactCorrupt
	}
	actualHash := sha256.Sum256(data)
	if hex.EncodeToString(actualHash[:]) != expectedSHA256 {
		return nil, evidence.ErrArtifactCorrupt
	}
	return data, nil
}

func (r *ArtifactReader) Close() {
	r.transport.CloseIdleConnections()
}

func isMissingArtifactObject(err error) bool {
	response := minio.ToErrorResponse(err)
	if response.StatusCode != http.StatusNotFound {
		return false
	}
	switch response.Code {
	case "NoSuchKey", "NoSuchObject", "XMinioInvalidObjectName":
		return true
	default:
		return false
	}
}
