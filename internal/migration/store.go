package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// LockInfo stores metadata inside the .lock object for clear contention diagnostics.
type LockInfo struct {
	Actor      string `json:"actor"`
	Hostname   string `json:"hostname"`
	PID        int    `json:"pid"`
	Operation  string `json:"operation"`
	AcquiredAt string `json:"acquired_at"`
}

// Store abstracts persistence and locking for CSV audit logs.
type Store interface {
	Location() string
	ReadFile(ctx context.Context, name string) ([]byte, error)
	WriteFile(ctx context.Context, name string, data []byte) error
	ListFiles(ctx context.Context, suffix string) ([]string, error)
	AcquireLock(ctx context.Context, info LockInfo) error
	ReleaseLock(ctx context.Context) error
}

// =============================================================================
// LocalStore (local migrations/ directory)
// =============================================================================

type LocalStore struct {
	Dir string
}

func NewLocalStore(dir string) *LocalStore {
	return &LocalStore{Dir: dir}
}

func (s *LocalStore) Location() string {
	return s.Dir
}

func (s *LocalStore) ReadFile(_ context.Context, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, name))
	if os.IsNotExist(err) {
		return nil, os.ErrNotExist
	}
	return data, err
}

func (s *LocalStore) WriteFile(_ context.Context, name string, data []byte) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, name), data, 0o644)
}

func (s *LocalStore) ListFiles(_ context.Context, suffix string) ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *LocalStore) AcquireLock(_ context.Context, info LockInfo) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(s.Dir, ".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			existing, _ := os.ReadFile(lockPath)
			return fmt.Errorf("state lock already held at %s (%s)", s.Dir, strings.TrimSpace(string(existing)))
		}
		return err
	}
	defer f.Close()
	if info.AcquiredAt == "" {
		info.AcquiredAt = time.Now().UTC().Format(time.RFC3339)
	}
	payload, _ := json.Marshal(info)
	_, err = f.Write(payload)
	return err
}

func (s *LocalStore) ReleaseLock(_ context.Context) error {
	err := os.Remove(filepath.Join(s.Dir, ".lock"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// =============================================================================
// S3Store (zero-config audit ledger + If-None-Match distributed lock)
// =============================================================================

type S3Store struct {
	client      *s3.Client
	region      string
	bucket      string
	keyPrefix   string
	bootsrapped bool
}

// NewZeroConfigS3Store resolves the AWS Account ID via STS and derives
// karnadhar-state-<account>-<region> unless bucketOverride is provided.
func NewZeroConfigS3Store(ctx context.Context, cfg aws.Config, project, env, bucketOverride string) (*S3Store, error) {
	bucket := bucketOverride
	if bucket == "" {
		stsClient := sts.NewFromConfig(cfg)
		ident, err := stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			return nil, fmt.Errorf("resolve aws account for zero-congig state bucket: %w", err)
		}
		accountID := aws.ToString(ident.Account)
		region := cfg.Region
		if region == "" {
			region = "us-east-1"
		}
		bucket = fmt.Sprintf("karnadhar-state-%s-%s", accountID, region)
	}

	prefix := fmt.Sprintf("%s/%s/migrations", sanitizeKeySegment(project), sanitizeKeySegment(env))
	return &S3Store{
		client:    s3.NewFromConfig(cfg),
		region:    cfg.Region,
		bucket:    bucket,
		keyPrefix: prefix,
	}, nil
}

func (s *S3Store) Location() string {
	return fmt.Sprintf("s3://%s/%s/", s.bucket, s.keyPrefix)
}

func (s *S3Store) objectKey(name string) string {
	return s.keyPrefix + "/" + name
}

// endureBucket creates and hardens the state bucket on first write if missing.
func (s *S3Store) ensureBucket(ctx context.Context) error {
	if s.bootsrapped {
		return nil
	}

	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(s.bucket),
	})
	if err == nil {
		s.bootsrapped = true
		return nil
	}

	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || (apiErr.ErrorCode() != "NotFound" && apiErr.ErrorCode() != "404") {
		return fmt.Errorf("head state bucket %s: %w", s.bucket, err)
	}

	createIn := &s3.CreateBucketInput{
		Bucket: aws.String(s.bucket),
	}
	if s.region != "" && s.region != "us-east-1" {
		createIn.CreateBucketConfiguration = &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraint(s.region),
		}
	}
	if _, err := s.client.CreateBucket(ctx, createIn); err != nil {
		return fmt.Errorf("bootstrap state bucket %s: %w", s.bucket, err)
	}

	// Block all public access
	_, _ = s.client.PutPublicAccessBlock(ctx, &s3.PutPublicAccessBlockInput{
		Bucket: aws.String(s.bucket),
		PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
			BlockPublicAcls:       aws.Bool(true),
			IgnorePublicAcls:      aws.Bool(true),
			BlockPublicPolicy:     aws.Bool(true),
			RestrictPublicBuckets: aws.Bool(true),
		},
	})

	// Enable AES256 encryption
	_, _ = s.client.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{
		Bucket: aws.String(s.bucket),
		ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
			Rules: []types.ServerSideEncryptionRule{
				{
					ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{
						SSEAlgorithm: types.ServerSideEncryptionAes256,
					},
				},
			},
		},
	})

	// Enable versioning for immutable audit trail protection
	_, _ = s.client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: aws.String(s.bucket),
		VersioningConfiguration: &types.VersioningConfiguration{
			Status: types.BucketVersioningStatusEnabled,
		},
	})

	// Tag bucket for karnadhar discovery
	_, _ = s.client.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket: aws.String(s.bucket),
		Tagging: &types.Tagging{
			TagSet: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/role"), Value: aws.String("state-backend")},
			},
		},
	})

	s.bootsrapped = true
	return nil
}

func (s *S3Store) ReadFile(ctx context.Context, name string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(name)),
	})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NoSuchKey" || apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "NoSuchBucket" || apiErr.ErrorCode() == "404") {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}

func (s *S3Store) WriteFile(ctx context.Context, name string, data []byte) error {
	if err := s.ensureBucket(ctx); err != nil {
		return err
	}

	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(s.objectKey(name)),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("text/csv; charset=utf-8"),
	})
	return err
}

func (s *S3Store) ListFiles(ctx context.Context, suffix string) ([]string, error) {
	prefix := s.keyPrefix + "/"
	var files []string
	var token *string

	for {
		page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(s.bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		})
		if err != nil {
			var apiErr smithy.APIError
			if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NoSuchBucket" || apiErr.ErrorCode() == "404") {
				return nil, nil
			}
			return nil, err
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			name := strings.TrimPrefix(key, prefix)
			if name != "" && !strings.Contains(name, "/") && strings.HasSuffix(name, suffix) {
				files = append(files, name)
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			break
		}
		token = page.NextContinuationToken
	}

	sort.Strings(files)
	return files, nil
}

// AcquireLock automatically creates /.lock using S3 conditional write (If-None-Match: *)
func (s *S3Store) AcquireLock(ctx context.Context, info LockInfo) error {
	if err := s.ensureBucket(ctx); err != nil {
		return err
	}
	if info.AcquiredAt == "" {
		info.AcquiredAt = time.Now().UTC().Format(time.RFC3339)
	}
	payload, err := json.MarshalIndent(info, "", " ")
	if err != nil {
		return err
	}

	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(s.objectKey(".lock")),
		Body:        bytes.NewReader(payload),
		ContentType: aws.String("application/json"),
		IfNoneMatch: aws.String("*"),
	})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "PreconditionFailed" || apiErr.ErrorCode() == "ConditionalRequestConflict") {
			holder := s.describeLockHolder(ctx)
			return fmt.Errorf("state lock already held at %s%s", s.Location(), holder)
		}
		return fmt.Errorf("acquire S3 state lock: %w", err)
	}
	return nil
}

func (s *S3Store) describeLockHolder(ctx context.Context) string {
	raw, err := s.ReadFile(ctx, ".lock")
	if err != nil {
		return ""
	}
	var info LockInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return fmt.Sprintf("(%s)", strings.TrimSpace(string(raw)))
	}
	return fmt.Sprintf(
		"\n Holder: %s@%s (pid %d)\n Operation: %s\n Acquired: %s\n Hint: Wait for completion or run karnadhar unlock if stale",
		info.Actor, info.Hostname, info.PID, info.Operation, info.AcquiredAt,
	)
}

func (s *S3Store) ReleaseLock(ctx context.Context) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(".lock")),
	})
	return err
}

func sanitizeKeySegment(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, "/", "-")
	v = strings.ReplaceAll(v, " ", "-")

	if v == "" {
		return "default"
	}
	return v
}
