package amplify

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/amplify"
	"github.com/aws/aws-sdk-go-v2/service/amplify/types"
)

type AppReconciler struct {
	client *amplify.Client
}

func NewAppReconciler(cfg aws.Config) *AppReconciler {
	return &AppReconciler{
		client: amplify.NewFromConfig(cfg),
	}
}

func (r *AppReconciler) Kind() string { return "AmplifyApp" }

func (r *AppReconciler) findAppByName(ctx context.Context, name string) (*types.App, error) {
	var nextToken *string
	for {
		out, err := r.client.ListApps(ctx, &amplify.ListAppsInput{
			NextToken:  nextToken,
			MaxResults: 50,
		})
		if err != nil {
			return nil, err
		}
		for i := range out.Apps {
			if aws.ToString(out.Apps[i].Name) == name {
				return &out.Apps[i], nil
			}
		}
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			break
		}
		nextToken = out.NextToken
	}
	return nil, nil
}

func getEnvVariables(res manifest.ResourceManifest) map[string]string {
	raw, ok := res.Spec["environmentVariables"].(map[string]string)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = fmt.Sprintf("%v", v)
	}
	return out
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (r *AppReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	repo := strings.TrimSpace(res.GetString("repository", ""))
	platform := strings.ToUpper(strings.TrimSpace(res.GetString("platform", "WEB")))
	desc := res.GetString("description", "")
	wantEnv := getEnvVariables(res)

	live, err := r.findAppByName(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("list amplify apps for %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create AmplifyApp %q (platform=%s, repo=%s)", res.Name, platform, repo),
		}, nil
	}

	appID := aws.ToString(live.AppId)
	drifted := aws.ToString(live.Repository) != repo ||
		string(live.Platform) != platform ||
		aws.ToString(live.Description) != desc ||
		!equalStringMaps(live.EnvironmentVariables, wantEnv)

	if drifted {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update Amplify %q (%s)", res.Name, appID),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("AmplifyApp %q (%s) is up to date", res.Name, appID),
	}, nil
}

func (r *AppReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	repo := strings.TrimSpace(res.GetString("repository", ""))
	platform := types.Platform(strings.ToUpper(strings.TrimSpace(res.GetString("platform", "WEB"))))
	desc := res.GetString("description", "")
	buildSpec := res.GetString("buildSpec", "")
	iamRoleARN := strings.TrimSpace(res.GetString("iamServiceRoleArn", ""))
	branchName := strings.TrimSpace(res.GetString("branchName", ""))
	wantEnv := getEnvVariables(res)

	var accessToken *string
	if tokenEnv := strings.TrimSpace(res.GetString("accessTokenEnv", "")); tokenEnv != "" {
		if token := strings.TrimSpace(os.Getenv(tokenEnv)); token != "" {
			accessToken = aws.String(token)
		}
	}

	live, err := r.findAppByName(ctx, res.Name)
	if err != nil {
		return nil, fmt.Errorf("list amplify apps for %s: %w", res.Name, err)
	}

	var app *types.App
	if live == nil {
		input := &amplify.CreateAppInput{
			Name:                 aws.String(res.Name),
			Description:          aws.String(desc),
			Platform:             platform,
			EnvironmentVariables: wantEnv,
			Tags: map[string]string{
				"karnadhar.dev/managed-by": "karnadhar",
				"karnadhar.dev/name":       res.Name,
			},
		}
		if repo != "" {
			input.Repository = aws.String(repo)
		}
		if accessToken != nil {
			input.AccessToken = accessToken
		}
		if buildSpec != "" {
			input.BuildSpec = aws.String(buildSpec)
		}
		if iamRoleARN != "" {
			input.IamServiceRoleArn = aws.String(iamRoleARN)
		}

		out, err := r.client.CreateApp(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create amplify app %s: %w", res.Name, err)
		}
		app = out.App
	} else {
		updateInput := &amplify.UpdateAppInput{
			AppId:                live.AppId,
			Name:                 aws.String(res.Name),
			Description:          aws.String(desc),
			Platform:             platform,
			EnvironmentVariables: wantEnv,
		}
		if repo != "" {
			updateInput.Repository = aws.String(repo)
		}
		if accessToken != nil {
			updateInput.AccessToken = accessToken
		}
		if buildSpec != "" {
			updateInput.BuildSpec = aws.String(buildSpec)
		}
		if iamRoleARN != "" {
			updateInput.IamServiceRoleArn = aws.String(iamRoleARN)
		}

		out, err := r.client.UpdateApp(ctx, updateInput)
		if err != nil {
			return nil, fmt.Errorf("update amplify app %s: %w", res.Name, err)
		}
		app = out.App
	}

	appID := aws.ToString(app.AppId)
	defaultDomain := aws.ToString(app.DefaultDomain)

	if branchName != "" {
		if _, err := r.client.GetBranch(ctx, &amplify.GetBranchInput{
			AppId:      aws.String(appID),
			BranchName: aws.String(branchName),
		}); err != nil {
			_, _ = r.client.CreateBranch(ctx, &amplify.CreateBranchInput{
				AppId:           aws.String(appID),
				BranchName:      aws.String(branchName),
				EnableAutoBuild: aws.Bool(true),
			})
		}
	}

	return map[string]string{
		"id":            appID,
		"appId":         appID,
		"arn":           aws.ToString(app.AppArn),
		"defaultDomain": defaultDomain,
		"url":           fmt.Sprintf("https://%s.%s", firstNonEmpty(branchName, "main"), defaultDomain),
	}, nil
}

func (r *AppReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findAppByName(ctx, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteApp(ctx, &amplify.DeleteAppInput{
		AppId: live.AppId,
	})
	return err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
