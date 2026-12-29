package sdk

import (
	"context"
	"fmt"
	"net/rpc"
	"os"
	"os/exec"

	"github.com/adu013/karnadhar/pkg/engine"
	"github.com/adu013/karnadhar/pkg/manifest"
	"github.com/adu013/karnadhar/pkg/migration"
)

// PluginClient manages the child provider process and its net/rpc connection.
type PluginClient struct {
	cmd *exec.Cmd
	rpc *rpc.Client
}

func (c *PluginClient) Close() error {
	if c == nil {
		return nil
	}
	if c.rpc != nil {
		_ = c.rpc.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Wait()
	}
	return nil
}

// DialPlugin launches a provider plugin binary over stdin/stdout, runs Init,
// and returns a Store and Engine backed by that plugin process.
func DialPlugin(binPath, workDir string, cfg manifest.ProjectConfig) (*PluginClient, migration.Store, *engine.Engine, error) {
	cmd := exec.Command(binPath)
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("plugin stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("plugin stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, fmt.Errorf("start plugin %s: %w", binPath, err)
	}

	client := &PluginClient{
		cmd: cmd,
		rpc: rpc.NewClient(stdioConn{ReadCloser: stdout, WriteCloser: stdin}),
	}

	if err := client.rpc.Call("Plugin.Init", InitArgs{WorkDir: workDir, Config: cfg}, &struct{}{}); err != nil {
		_ = client.Close()
		return nil, nil, nil, err
	}

	var kinds []string
	if err := client.rpc.Call("Plugin.Kinds", struct{}{}, &kinds); err != nil {
		_ = client.Close()
		return nil, nil, nil, err
	}

	store := &rpcStore{client: client.rpc}
	eng := engine.New(store)
	for _, k := range kinds {
		eng.Register(&rpcReconciler{client: client.rpc, kind: k})
	}
	return client, store, eng, nil
}

type rpcStore struct {
	client *rpc.Client
}

func (s *rpcStore) Location() string {
	var loc string
	_ = s.client.Call("Plugin.StoreLocation", struct{}{}, &loc)
	return loc
}

func (s *rpcStore) ReadFile(_ context.Context, name string) ([]byte, error) {
	var out []byte
	err := s.client.Call("Plugin.StoreRead", name, &out)
	if err != nil && err.Error() == os.ErrNotExist.Error() {
		return nil, os.ErrNotExist
	}
	return out, err
}

func (s *rpcStore) WriteFile(_ context.Context, name string, data []byte) error {
	return s.client.Call("Plugin.StoreWrite", FileArgs{Name: name, Data: data}, &struct{}{})
}

func (s *rpcStore) ListFiles(_ context.Context, suffix string) ([]string, error) {
	var files []string
	err := s.client.Call("Plugin.StoreList", suffix, &files)
	return files, err
}

func (s *rpcStore) AcquireLock(_ context.Context, info migration.LockInfo) error {
	return s.client.Call("Plugin.StoreLock", LockArgs{Info: info}, &struct{}{})
}

func (s *rpcStore) ReleaseLock(_ context.Context) error {
	return s.client.Call("Plugin.StoreUnlock", struct{}{}, &struct{}{})
}

type rpcReconciler struct {
	client *rpc.Client
	kind   string
}

func (r *rpcReconciler) Kind() string { return r.kind }

func (r *rpcReconciler) Plan(_ context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	var diff engine.Diff
	err := r.client.Call("Plugin.Plan", PlanArgs{Manifest: res}, &diff)
	return diff, err
}

func (r *rpcReconciler) Apply(_ context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	var resp ApplyResp
	err := r.client.Call("Plugin.Apply", PlanArgs{Manifest: res}, &resp)
	return resp.Outputs, err
}

func (r *rpcReconciler) Destroy(_ context.Context, res manifest.ResourceManifest) error {
	return r.client.Call("Plugin.Destroy", PlanArgs{Manifest: res}, &struct{}{})
}

func (r *rpcReconciler) Adopt(_ context.Context, name, cloudID string) (manifest.ResourceManifest, map[string]string, error) {
	var resp AdoptResp
	err := r.client.Call("Plugin.Adopt", AdoptArgs{Kind: r.kind, Name: name, CloudID: cloudID}, &resp)
	return resp.Manifest, resp.Outputs, err
}
