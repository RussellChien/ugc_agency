// Package storage uploads files and returns expiring links to them, so vendor
// APIs that only accept URLs can fetch our inputs without the bucket being public.
package storage

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// MaxLinkTTL is the longest link R2 allows (7 days).
const MaxLinkTTL = 7 * 24 * time.Hour

// R2 stores files in a Cloudflare R2 bucket through its S3-compatible API.
type R2 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
	ttl     time.Duration
}

// R2Config is what NewR2 needs. Endpoint defaults to the account's R2 endpoint.
type R2Config struct {
	AccountID, AccessKeyID, SecretAccessKey, Bucket string
	// LinkTTL is how long links stay valid; default 1 hour, max 7 days.
	LinkTTL time.Duration
	// Endpoint and PathStyle are for tests against a local server.
	Endpoint  string
	PathStyle bool
}

// NewR2 builds an R2 client following Cloudflare's aws-sdk-go-v2 example.
func NewR2(ctx context.Context, c R2Config) (*R2, error) {
	if c.Bucket == "" {
		return nil, fmt.Errorf("r2: no bucket set")
	}
	ttl := c.LinkTTL
	if ttl == 0 {
		ttl = time.Hour
	}
	if ttl > MaxLinkTTL {
		return nil, fmt.Errorf("r2: link TTL %s is over the 7-day maximum", ttl)
	}
	endpoint := c.Endpoint
	if endpoint == "" {
		if c.AccountID == "" {
			return nil, fmt.Errorf("r2: no account id set")
		}
		endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", c.AccountID)
	}
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, "")),
		config.WithRegion("auto"), // required by the SDK, not used by R2
	)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = c.PathStyle
		// Send checksums only where S3 requires them, the most widely
		// supported form for S3-compatible stores.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	return &R2{client: client, presign: s3.NewPresignClient(client), bucket: c.Bucket, ttl: ttl}, nil
}

// Put uploads the local file at path under key and returns an expiring GET link.
func (r *R2) Put(ctx context.Context, key, path, contentType string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := r.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(r.bucket),
		Key:         aws.String(key),
		Body:        f,
		ContentType: aws.String(contentType),
	}); err != nil {
		return "", fmt.Errorf("r2: upload %s: %w", key, err)
	}
	return r.Link(ctx, key)
}

// Link returns an expiring GET link to key.
func (r *R2) Link(ctx context.Context, key string) (string, error) {
	req, err := r.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(r.ttl))
	if err != nil {
		return "", fmt.Errorf("r2: link %s: %w", key, err)
	}
	return req.URL, nil
}
