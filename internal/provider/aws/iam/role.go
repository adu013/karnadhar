package iam

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

type RoleReconciler struct {
	client *iam.Client
}

func NewRoleReconciler(cfg aws.Config) *RoleReconciler {
	return &RoleReconciler{client: iam.NewFromConfig(cfg)}
}

func (r *RoleReconciler) Kind() string { return "IAMRole" }

func buildTrustPolicy(res manifest.ResourceManifest) (string, error) {
	if raw := res.GetString("assumeRolePolicy", ""); raw != "" {
		return compactJSON(raw)
	}
	svc := res.GetString("assumeRoleService", "https://amazonaws.com")
	doc := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":%q}, "Action":"sts:AssumeRole"}]}`, svc)
	return compactJSON(doc)
}

func getStringSlice(res manifest.ResourceManifest, key string) []string {
	v, ok := res.Spec[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch items := v.(type) {
	case []string:
		out = append(out, items...)
	case []any:
		for _, item := range items {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (r *RoleReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantTrust, err := buildTrustPolicy(res)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("IAMRole %q: invalid trust policy: %w", res.Name, err)
	}
	wantPolicies := getStringSlice(res, "managedPolicies")
	wantProfile := res.GetBool("instanceProfile", false)

	out, err := r.client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(res.Name)})
	if err != nil {
		var notFound *types.NoSuchEntityException
		if errors.As(err, &notFound) {
			return engine.Diff{
				Action:  engine.ActionCreate,
				Summary: fmt.Sprintf("Create IAMRole %q (policies=%d, instanceProfile=%v)", res.Name, len(wantPolicies), wantProfile),
			}, nil
		}
		return engine.Diff{}, fmt.Errorf("get role %s: %w", res.Name, err)
	}

	unescaped, err := url.QueryUnescape(aws.ToString(out.Role.AssumeRolePolicyDocument))
	if err != nil {
		return engine.Diff{}, fmt.Errorf("unescape trust policy %s: %w", res.Name, err)
	}
	liveTrust, err := compactJSON(unescaped)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("compact trust policy %s: %w", res.Name, err)
	}

	attOut, err := r.client.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(res.Name)})
	if err != nil {
		return engine.Diff{}, fmt.Errorf("list attached Policies %s: %w", res.Name, err)
	}
	var livePolicies []string
	for _, p := range attOut.AttachedPolicies {
		livePolicies = append(livePolicies, aws.ToString(p.PolicyArn))
	}
	sort.Strings(livePolicies)

	hasProfile := false
	if _, err := r.client.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{InstanceProfileName: aws.String(res.Name)}); err == nil {
		hasProfile = true
	}

	if liveTrust != wantTrust || fmt.Sprint(livePolicies) != fmt.Sprint(wantPolicies) || hasProfile != wantProfile {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update IAMRole %q (%s) trust/policies/profile", res.Name, aws.ToString(out.Role.Arn)),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("IAMRole %q (%s) is up to date", res.Name, aws.ToString(out.Role.Arn)),
	}, nil
}

func (r *RoleReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantTrust, err := buildTrustPolicy(res)
	if err != nil {
		return nil, fmt.Errorf("IAMRole %q: invalid trust policy: %w", res.Name, err)
	}
	wantPolicies := getStringSlice(res, "managedPolicies")
	wantProfile := res.GetBool("instanceProfile", false)

	var roleARN string
	out, err := r.client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(res.Name)})
	if err != nil {
		var notFound *types.NoSuchEntityException
		if !errors.As(err, &notFound) {
			return nil, fmt.Errorf("get role %s: %w", res.Name, err)
		}
		createOut, err := r.client.CreateRole(ctx, &iam.CreateRoleInput{
			RoleName:                 aws.String(res.Name),
			AssumeRolePolicyDocument: aws.String(wantTrust),
			Description:              aws.String(res.GetString("description", "Managed by Karnadhar")),
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create role %s: %w", res.Name, err)
		}
		roleARN = aws.ToString(createOut.Role.Arn)
	} else {
		roleARN = aws.ToString(out.Role.Arn)
		if _, err := r.client.UpdateAssumeRolePolicy(ctx, &iam.UpdateAssumeRolePolicyInput{
			RoleName:       aws.String(res.Name),
			PolicyDocument: aws.String(wantTrust),
		}); err != nil {
			return nil, fmt.Errorf("Update trust policy %s: %w", res.Name, err)
		}
	}

	attOut, err := r.client.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(res.Name)})
	if err != nil {
		return nil, fmt.Errorf("list attached policies %s: %w", res.Name, err)
	}
	liveSet := make(map[string]bool)
	for _, p := range attOut.AttachedPolicies {
		liveSet[aws.ToString(p.PolicyArn)] = true
	}
	wantSet := make(map[string]bool)
	for _, arn := range wantPolicies {
		wantSet[arn] = true
		if !liveSet[arn] {
			if _, err := r.client.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{
				RoleName:  aws.String(res.Name),
				PolicyArn: aws.String(arn),
			}); err != nil {
				return nil, fmt.Errorf("attach policy %s to %s: %w", arn, res.Name, err)
			}
		}
	}
	for arn := range liveSet {
		if !wantSet[arn] {
			if _, err := r.client.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{
				RoleName:  aws.String(res.Name),
				PolicyArn: aws.String(arn),
			}); err != nil {
				return nil, fmt.Errorf("detach policy %s from %s: %w", arn, res.Name, err)
			}
		}
	}

	outputs := map[string]string{
		"id":  res.Name,
		"arn": roleARN,
	}

	profOut, err := r.client.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{
		InstanceProfileName: aws.String(res.Name),
	})
	hasProfile := err == nil

	if wantProfile {
		if !hasProfile {
			createdProf, err := r.client.CreateInstanceProfile(ctx, &iam.CreateInstanceProfileInput{
				InstanceProfileName: aws.String(res.Name),
			})
			if err != nil {
				return nil, fmt.Errorf("create instance profile %s: %w", res.Name, err)
			}
			if _, err := r.client.AddRoleToInstanceProfile(ctx, &iam.AddRoleToInstanceProfileInput{
				InstanceProfileName: aws.String(res.Name),
				RoleName:            aws.String(res.Name),
			}); err != nil {
				return nil, fmt.Errorf("add role to instance profile %s: %w", res.Name, err)
			}
			outputs["instanceProfileArn"] = aws.ToString(createdProf.InstanceProfile.Arn)
		} else {
			outputs["instanceProfileArn"] = aws.ToString(profOut.InstanceProfile.Arn)
		}
	} else if hasProfile {
		_, _ = r.client.RemoveRoleFromInstanceProfile(ctx, &iam.RemoveRoleFromInstanceProfileInput{
			InstanceProfileName: aws.String(res.Name),
			RoleName:            aws.String(res.Name),
		})

		_, _ = r.client.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{
			InstanceProfileName: aws.String(res.Name),
		})
	}

	return outputs, nil
}

func (r *RoleReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	if _, err := r.client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(res.Name)}); err != nil {
		var notFound *types.NoSuchEntityException
		if errors.As(err, &notFound) {
			return nil
		}
	}

	// Remove role from instance profile and delete the profile if it exists
	if _, err := r.client.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{
		InstanceProfileName: aws.String(res.Name),
	}); err != nil {
		_, _ = r.client.RemoveRoleFromInstanceProfile(ctx, &iam.RemoveRoleFromInstanceProfileInput{
			InstanceProfileName: aws.String(res.Name),
			RoleName:            aws.String(res.Name),
		})
		if _, err := r.client.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{
			InstanceProfileName: aws.String(res.Name),
		}); err != nil {
			return fmt.Errorf("delete instance profile %s: %w", res.Name, err)
		}
	}

	// Detach all managed policies attached to the role
	attOut, err := r.client.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{
		RoleName: aws.String(res.Name),
	})
	if err != nil {
		return fmt.Errorf("list attached policies %s: %w", res.Name, err)
	}
	for _, p := range attOut.AttachedPolicies {
		if _, err := r.client.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{
			RoleName:  aws.String(res.Name),
			PolicyArn: p.PolicyArn,
		}); err != nil {
			return fmt.Errorf("detach policy %s from %s: %w", aws.ToString(p.PolicyArn), res.Name, err)
		}
	}

	// Delete any inline policies attached to the role
	inlineOut, err := r.client.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{
		RoleName: aws.String(res.Name),
	})
	if err != nil {
		for _, polName := range inlineOut.PolicyNames {
			_, _ = r.client.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{
				RoleName:   aws.String(res.Name),
				PolicyName: aws.String(polName),
			})
		}
	}

	// Delete the IAM role
	if _, err := r.client.DeleteRole(ctx, &iam.DeleteRoleInput{
		RoleName: aws.String(res.Name),
	}); err != nil {
		return fmt.Errorf("delete role %s: %w", res.Name, err)
	}
	return nil
}
