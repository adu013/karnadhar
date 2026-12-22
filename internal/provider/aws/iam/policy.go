package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type PolicyReconciler struct {
	client    *iam.Client
	stsClient *sts.Client
}

func NewPolicyReconciler(cfg aws.Config) *PolicyReconciler {
	return &PolicyReconciler{
		client:    iam.NewFromConfig(cfg),
		stsClient: sts.NewFromConfig(cfg),
	}
}

func (r *PolicyReconciler) Kind() string { return "IAMPolicy" }

func (r *PolicyReconciler) policyARN(ctx context.Context, name string) (string, error) {
	indent, err := r.stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("resolve aws account for policy %s: %w", name, err)
	}
	return fmt.Sprintf("arn:aws:iam::%s:policy/%s", aws.ToString(indent.Account), name), nil
}

func compactJSON(raw string) (string, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(raw)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (r *PolicyReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantRaw := res.GetString("document", "")
	if wantRaw == "" {
		return engine.Diff{}, fmt.Errorf("IAMPolicy %q: spec.document is required", res.Name)
	}
	wantDoc, err := compactJSON(wantRaw)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("IAMPolicy %q: invalid JSON document: %w", res.Name, err)
	}

	arn, err := r.policyARN(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}

	polOut, err := r.client.GetPolicy(ctx, &iam.GetPolicyInput{
		PolicyArn: aws.String(arn),
	})
	if err != nil {
		var notFound *types.NoSuchEntityException
		if errors.As(err, &notFound) {
			return engine.Diff{
				Action:  engine.ActionCreate,
				Summary: fmt.Sprintf("Create IAMPolicy %q", res.Name),
			}, nil
		}
		return engine.Diff{}, fmt.Errorf("get policy %s: %w", res.Name, err)
	}

	verOut, err := r.client.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{
		PolicyArn: aws.String(arn),
		VersionId: polOut.Policy.DefaultVersionId,
	})
	if err != nil {
		return engine.Diff{}, fmt.Errorf("get policy version %s: %w", res.Name, err)
	}

	unescaped, err := url.QueryUnescape(aws.ToString(verOut.PolicyVersion.Document))
	if err != nil {
		return engine.Diff{}, fmt.Errorf("unescape live policy %s: %w", res.Name, err)
	}

	liveDoc, err := compactJSON(unescaped)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("compact live policy %s: %w", res.Name, err)
	}

	if liveDoc != wantDoc {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update IAMPolict %q (%s) policy document", res.Name, arn),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("IAMPolicy %q (%s) is up to date", res.Name, arn),
	}, nil
}

func (r *PolicyReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantRaw := res.GetString("document", "")
	if wantRaw == "" {
		return nil, fmt.Errorf("IAMPolicy %q: spec.document is required", res.Name)
	}
	wantDoc, err := compactJSON(wantRaw)
	if err != nil {
		return nil, fmt.Errorf("IAMPolicy %q: invalid JSON document: %w", res.Name, err)
	}

	arn, err := r.policyARN(ctx, res.Name)
	if err != nil {
		return nil, err
	}

	_, err = r.client.GetPolicy(ctx, &iam.GetPolicyInput{
		PolicyArn: aws.String(arn),
	})
	if err != nil {
		var notFound *types.NoSuchEntityException
		if errors.As(err, &notFound) && !strings.Contains(err.Error(), "NoSuchEntity") {
			return nil, fmt.Errorf("get policy %s: %w", res.Name, err)
		}
		out, err := r.client.CreatePolicy(ctx, &iam.CreatePolicyInput{
			PolicyName:     aws.String(res.Name),
			Description:    aws.String(res.GetString("description", "managed by Karnadhar")),
			PolicyDocument: aws.String(wantDoc),
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create policy %s: %w", res.Name, err)
		}
		return map[string]string{
			"id":  res.Name,
			"arn": aws.ToString(out.Policy.Arn),
		}, nil
	}

	// Prune oldest non-default version if AWS's 5-version limit is reached
	vers, err := r.client.ListPolicyVersions(ctx, &iam.ListPolicyVersionsInput{
		PolicyArn: aws.String(arn),
	})
	if err == nil && len(vers.Versions) >= 5 {
		for i := len(vers.Versions) - 1; i >= 0; i-- {
			if !vers.Versions[i].IsDefaultVersion {
				_, _ = r.client.DeletePolicyVersion(ctx, &iam.DeletePolicyVersionInput{
					PolicyArn: aws.String(arn),
					VersionId: vers.Versions[i].VersionId,
				})
				break
			}
		}
	}

	if _, err := r.client.CreatePolicyVersion(ctx, &iam.CreatePolicyVersionInput{
		PolicyArn:      aws.String(arn),
		PolicyDocument: aws.String(wantDoc),
		SetAsDefault:   true,
	}); err != nil {
		return nil, fmt.Errorf("update policy %s: %w", res.Name, err)
	}

	return map[string]string{
		"id":  res.Name,
		"arn": arn,
	}, nil
}

func (r *PolicyReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	arn, err := r.policyARN(ctx, res.Name)
	if err != nil {
		return err
	}

	entities, err := r.client.ListEntitiesForPolicy(ctx, &iam.ListEntitiesForPolicyInput{
		PolicyArn: aws.String(arn),
	})
	if err != nil {
		var notFound *types.NoSuchEntityException
		if errors.As(err, &notFound) {
			return nil
		}
		return err
	}

	for _, role := range entities.PolicyRoles {
		_, _ = r.client.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{
			PolicyArn: aws.String(arn),
			RoleName:  role.RoleName,
		})
	}
	for _, user := range entities.PolicyUsers {
		_, _ = r.client.DetachUserPolicy(ctx, &iam.DetachUserPolicyInput{
			PolicyArn: aws.String(arn),
			UserName:  user.UserName,
		})
	}
	for _, grp := range entities.PolicyGroups {
		_, _ = r.client.DetachGroupPolicy(ctx, &iam.DetachGroupPolicyInput{
			PolicyArn: aws.String(arn),
			GroupName: grp.GroupName,
		})
	}

	if vers, err := r.client.ListPolicyVersions(ctx, &iam.ListPolicyVersionsInput{
		PolicyArn: aws.String(arn),
	}); err == nil {
		for _, v := range vers.Versions {
			if !v.IsDefaultVersion {
				_, _ = r.client.DeletePolicyVersion(ctx, &iam.DeletePolicyVersionInput{
					PolicyArn: aws.String(arn),
					VersionId: v.VersionId,
				})
			}
		}
	}

	_, err = r.client.DeletePolicy(ctx, &iam.DeletePolicyInput{
		PolicyArn: aws.String(arn),
	})
	return err
}
