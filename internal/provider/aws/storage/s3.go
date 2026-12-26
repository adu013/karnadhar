package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
)

type S3BuckerReconciler struct {
	client *s3.Client
	region string
}

func NewS3BucketReconciler(cfg aws.Config) *S3BuckerReconciler {
	return &S3BuckerReconciler{
		client: s3.NewFromConfig(cfg),
		region: cfg.Region,
	}
}

func (r *S3BuckerReconciler) Kind() string { return "S3Bucket" }

// bucketExists checks live AWS for the bucket and reports if it exists.
func (r *S3BuckerReconciler) bucketExists(ctx context.Context, bucketName string) (bool, error) {
	_, err := r.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(bucketName),
	})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "404") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// isVersioningEnabled checks live AWS versioning state for drift detection.
func (r *S3BuckerReconciler) isVersioningEnabled(ctx context.Context, bucketName string) (bool, error) {
	out, err := r.client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{
		Bucket: aws.String(bucketName),
	})
	if err != nil {
		return false, err
	}
	return out.Status == types.BucketVersioningStatusEnabled, nil
}

func (r *S3BuckerReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantVersioning := res.GetBool("versioning", false)
	wantPublic := res.GetBool("public", false)

	exists, err := r.bucketExists(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if !exists {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create S3Bucket %q (versioning=%v, public=%v, encryption=AES256)", res.Name, wantVersioning, wantPublic),
		}, nil
	}

	// Check live versioning drift
	gotVersioning, err := r.isVersioningEnabled(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if gotVersioning != wantVersioning {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update S3Bucket %q (versioning %v -> %v)", res.Name, gotVersioning, wantVersioning),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("S3Bucket %q is up to date", res.Name),
	}, nil
}

func (r *S3BuckerReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantVersioning := res.GetBool("versioning", false)
	wantPublic := res.GetBool("public", false)

	exists, err := r.bucketExists(ctx, res.Name)
	if err != nil {
		return nil, err
	}

	// Create bucket if missing (handling us-east-1 LocationConstraint quirk)
	if !exists {
		input := &s3.CreateBucketInput{
			Bucket: aws.String(res.Name),
		}
		if r.region != "" && r.region != "us-east-1" {
			input.CreateBucketConfiguration = &types.CreateBucketConfiguration{
				LocationConstraint: types.BucketLocationConstraint(r.region),
			}
		}
		if _, err := r.client.CreateBucket(ctx, input); err != nil {
			return nil, fmt.Errorf("create bucket %s: %w", res.Name, err)
		}
	}

	// Default: Block all public access unless public=true
	if !wantPublic {
		_, err := r.client.PutPublicAccessBlock(ctx, &s3.PutPublicAccessBlockInput{
			Bucket: aws.String(res.Name),
			PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
				BlockPublicAcls:       aws.Bool(true),
				IgnorePublicAcls:      aws.Bool(true),
				BlockPublicPolicy:     aws.Bool(true),
				RestrictPublicBuckets: aws.Bool(true),
			},
		})
		if err != nil {
			return nil, fmt.Errorf("put public access block: %w", err)
		}
	}

	// Default: Enable AES256 encryption
	_, err = r.client.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{
		Bucket: aws.String(res.Name),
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
	if err != nil {
		return nil, fmt.Errorf("put bucket encryption: %w", err)
	}

	// Reconcile Versioning
	verStatus := types.BucketVersioningStatusSuspended
	if wantVersioning {
		verStatus = types.BucketVersioningStatusEnabled
	}
	_, err = r.client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: aws.String(res.Name),
		VersioningConfiguration: &types.VersioningConfiguration{
			Status: verStatus,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("put bucket versioning: %w", err)
	}

	// Tag bucket for Karnadhar discovery
	_, err = r.client.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket: aws.String(res.Name),
		Tagging: &types.Tagging{
			TagSet: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("put bucket tagging: %w", err)
	}

	return map[string]string{
		"id":  res.Name,
		"arn": fmt.Sprintf("arn:aws:s3:::%s", res.Name),
	}, nil
}

func (r *S3BuckerReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	exists, err := r.bucketExists(ctx, res.Name)
	if err != nil || !exists {
		return err
	}
	_, err = r.client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket: aws.String(res.Name),
	})
	return err
}

func (r *S3BuckerReconciler) Adopt(ctx context.Context, name, cloudID string) (manifest.ResourceManifest, map[string]string, error) {
	bucketName := cloudID
	if bucketName == "" {
		bucketName = name
	}

	exists, err := r.bucketExists(ctx, bucketName)
	if err != nil {
		return manifest.ResourceManifest{}, nil, err
	}
	if !exists {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("s3 bucket %q not found in AWS", bucketName)
	}

	versioning, err := r.isVersioningEnabled(ctx, bucketName)
	if err != nil {
		return manifest.ResourceManifest{}, nil, err
	}

	public := false
	pab, err := r.client.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{
		Bucket: aws.String(bucketName),
	})
	if err != nil || pab.PublicAccessBlockConfiguration == nil ||
		!aws.ToBool(pab.PublicAccessBlockConfiguration.BlockPublicAcls) {
		public = true
	}

	// Tag bucket so Karnadhar recognizes ownership
	_, err = r.client.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket: aws.String(bucketName),
		Tagging: &types.Tagging{
			TagSet: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(bucketName)},
			},
		},
	})
	if err != nil {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("tag adopted bucket %s: %w", bucketName, err)
	}

	res := manifest.ResourceManifest{
		Kind: "S3Bucket",
		Name: bucketName,
		Spec: map[string]any{
			"versioning": versioning,
			"public":     public,
		},
	}
	return res, map[string]string{
		"id":  bucketName,
		"arn": fmt.Sprintf("arn:aws:s3:::%s", bucketName),
	}, nil
}
