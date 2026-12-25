package lambda

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

type FunctionReconciler struct {
	client *lambda.Client
}

func NewFunctionReconciler(cfg aws.Config) *FunctionReconciler {
	return &FunctionReconciler{
		client: lambda.NewFromConfig(cfg),
	}
}

func (r *FunctionReconciler) Kind() string { return "LambdaFunction" }

func defaultCodeFile(runtime string) string {
	switch {
	case strings.HasPrefix(runtime, "python"):
		return "index.py"
	case strings.HasPrefix(runtime, "nodejs"):
		return "index.mjs"
	default:
		return "bootstrap"
	}
}

func buildDeploymentZip(res manifest.ResourceManifest, runtime string) ([]byte, error) {
	if zipPath := strings.TrimSpace(res.GetString("zipFile", "")); zipPath != "" {
		data, err := os.ReadFile(zipPath)
		if err != nil {
			return nil, fmt.Errorf("read zipfile %q: %w", zipPath, err)
		}
		return data, nil
	}

	code := res.GetString("code", "")
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("either spec.code or spec.zipFile is required")
	}

	fileName := strings.TrimSpace(res.GetString("codeFile", ""))
	if fileName == "" {
		fileName = defaultCodeFile(runtime)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{
		Name:   fileName,
		Method: zip.Deflate,
	}
	hdr.SetMode(0o755)
	hdr.Modified = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write([]byte(code)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func zipSha256Base64(zipBytes []byte) string {
	sum := sha256.Sum256(zipBytes)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func getEnvMap(res manifest.ResourceManifest) map[string]string {
	raw, ok := res.Spec["environment"].(map[string]string)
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

func (r *FunctionReconciler) findFunction(ctx context.Context, name string) (*lambda.GetFunctionOutput, error) {
	out, err := r.client.GetFunction(ctx, &lambda.GetFunctionInput{
		FunctionName: aws.String(name),
	})
	if err != nil {
		var notFound *types.ResourceNotFoundException
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return out, err
	}
	return out, nil
}

func (r *FunctionReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	runtime := strings.TrimSpace(res.GetString("runtime", "python3.12"))
	handler := strings.TrimSpace(res.GetString("handler", "index.handler"))
	roleARN := strings.TrimSpace(res.GetString("roleArn", ""))
	if roleARN == "" {
		return engine.Diff{}, fmt.Errorf("LambdaFunction %q: spec.roleArn is required", res.Name)
	}
	memory := int32(res.GetInt("memorySize", 128))
	timeout := int32(res.GetInt("timeout", 3))
	desc := res.GetString("description", "")
	wantEnv := getEnvMap(res)

	zipBytes, err := buildDeploymentZip(res, runtime)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("LambdaFunction %q: %w", res.Name, err)
	}
	wantHash := zipSha256Base64(zipBytes)

	live, err := r.findFunction(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("get lambda function %s: %w", res.Name, err)
	}
	if live == nil || live.Configuration == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create LambdaFunction %q (runtime=%s, handler=%s)", res.Name, runtime, handler),
		}, nil
	}

	cfg := live.Configuration
	var liveEnv map[string]string
	if cfg.Environment != nil {
		liveEnv = cfg.Environment.Variables
	}

	drifted := string(cfg.Runtime) != runtime ||
		aws.ToString(cfg.Handler) != handler ||
		(!strings.HasPrefix(roleARN, "${") && aws.ToString(cfg.Role) != roleARN) ||
		aws.ToInt32(cfg.MemorySize) != memory ||
		aws.ToInt32(cfg.Timeout) != timeout ||
		aws.ToString(cfg.Description) != desc ||
		!equalStringMaps(liveEnv, wantEnv) ||
		aws.ToString(cfg.CodeSha256) != wantHash

	// Suppress unused sort import if needed
	_ = sort.Strings

	arn := aws.ToString(cfg.FunctionArn)
	if drifted {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update LambdaFunction %q (%s) code/config", res.Name, arn),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("LambdaFunction %q (%s) is up to date", res.Name, arn),
	}, nil
}

func (r *FunctionReconciler) waitUntilActive(ctx context.Context, name string) error {
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		live, err := r.findFunction(ctx, name)
		if err != nil {
			return err
		}
		if live != nil && live.Configuration != nil {
			state := live.Configuration.State
			lastUpdate := live.Configuration.LastUpdateStatus
			if (state == "" || state == types.StateActive) &&
				(lastUpdate == "" || lastUpdate == types.LastUpdateStatusSuccessful) {
				return nil
			}
			if state == types.StateFailed || lastUpdate == types.LastUpdateStatusFailed {
				return fmt.Errorf("lambda %s entered failed state: %s", name, aws.ToString(live.Configuration.StateReason))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("timed out waiting for lambda %s to become Active", name)
}

func (r *FunctionReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	runtime := strings.TrimSpace(res.GetString("runtime", "python3.12"))
	handler := strings.TrimSpace(res.GetString("handler", "index.handler"))
	roleARN := strings.TrimSpace(res.GetString("roleArn", ""))
	if roleARN == "" {
		return nil, fmt.Errorf("LambdaFunction %q: spec.roleArn is required", res.Name)
	}
	memory := int32(res.GetInt("memorySize", 128))
	timeout := int32(res.GetInt("timeout", 3))
	desc := res.GetString("description", "")
	wantEnv := getEnvMap(res)

	zipBytes, err := buildDeploymentZip(res, runtime)
	if err != nil {
		return nil, fmt.Errorf("LambdaFunction %q: %w", res.Name, err)
	}
	wantHash := zipSha256Base64(zipBytes)

	envCfg := &types.Environment{Variables: map[string]string{}}
	if len(wantEnv) > 0 {
		envCfg.Variables = wantEnv
	}

	live, err := r.findFunction(ctx, res.Name)
	if err != nil {
		return nil, fmt.Errorf("get lambda function %s: %w", res.Name, err)
	}

	if live == nil || live.Configuration == nil {
		input := &lambda.CreateFunctionInput{
			FunctionName: aws.String(res.Name),
			Runtime:      types.Runtime(runtime),
			Handler:      aws.String(handler),
			Role:         aws.String(roleARN),
			Code:         &types.FunctionCode{ZipFile: zipBytes},
			MemorySize:   aws.Int32(memory),
			Timeout:      aws.Int32(timeout),
			Description:  aws.String(desc),
			Environment:  envCfg,
			Tags: map[string]string{
				"karnadhar.dev/managed-by": "karnadhar",
				"karnadhar.dev/name":       res.Name,
			},
		}

		// Retry up to 20s if a newly created IAMRole hasn't propagated across AWS yet
		var out *lambda.CreateFunctionOutput
		deadline := time.Now().Add(20 * time.Second)
		for {
			out, err = r.client.CreateFunction(ctx, input)
			if err == nil {
				break
			}
			var invalidParam *types.InvalidParameterValueException
			if errors.As(err, &invalidParam) && strings.Contains(err.Error(), "cannot be assumed by Lambda") && time.Now().Before(deadline) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(3 * time.Second):
					continue
				}
			}
			return nil, fmt.Errorf("create lambda function %s: %w", res.Name, err)
		}

		_ = r.waitUntilActive(ctx, res.Name)
		arn := aws.ToString(out.FunctionArn)
		return map[string]string{
			"id":           arn,
			"arn":          arn,
			"functionName": res.Name,
		}, nil
	}

	arn := aws.ToString(live.Configuration.FunctionArn)

	if aws.ToString(live.Configuration.CodeSha256) != wantHash {
		if _, err := r.client.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{
			FunctionName: aws.String(res.Name),
			ZipFile:      zipBytes,
		}); err != nil {
			return nil, fmt.Errorf("update lambda code %s: %w", res.Name, err)
		}
		if err := r.waitUntilActive(ctx, res.Name); err != nil {
			return nil, err
		}
	}

	if _, err := r.client.UpdateFunctionConfiguration(ctx, &lambda.UpdateFunctionConfigurationInput{
		FunctionName: aws.String(res.Name),
		Runtime:      types.Runtime(runtime),
		Handler:      aws.String(handler),
		Role:         aws.String(roleARN),
		MemorySize:   aws.Int32(memory),
		Timeout:      aws.Int32(timeout),
		Description:  aws.String(desc),
		Environment:  envCfg,
	}); err != nil {
		return nil, fmt.Errorf("update lambda config %s: %w", res.Name, err)
	}
	_ = r.waitUntilActive(ctx, res.Name)

	return map[string]string{
		"id":           arn,
		"arn":          arn,
		"functionName": res.Name,
	}, nil
}

func (r *FunctionReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findFunction(ctx, res.Name)
	if err != nil || live == nil {
		return err
	}

	_, err = r.client.DeleteFunction(ctx, &lambda.DeleteFunctionInput{
		FunctionName: aws.String(res.Name),
	})
	return err
}
