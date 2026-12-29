package sdk

import (
	"context"
	"fmt"
	"io"
	"net/rpc"
	"os"

	"github.com/adu013/karnadhar/pkg/migration"
)

type stdioConn struct {
	io.ReadCloser
	io.WriteCloser
}

func (c stdioConn) Close() error {
	_ = c.ReadCloser.Close()
	return c.WriteCloser.Close()
}

type InitArgs struct {
	WorkDir string
	Config  ProjectConfig
}

type PlanArgs struct {
	Manifest ResourceManifest
}

type ApplyResp struct {
	Outputs map[string]string
}

type AdoptArgs struct {
	Kind    string
	Name    string
	CloudID string
}

type AdoptResp struct {
	Manifest ResourceManifest
	Outputs  map[string]string
}

type FileArgs struct {
	Name string
	Data []byte
}

type LockArgs struct {
	Info migration.LockInfo
}

type pluginServer struct {
	setup ProviderSetupFunc
	store Store
	eng   *Engine
}

func (p *pluginServer) Init(args InitArgs, _ *struct{}) error {
	st, eng, err := p.setup(context.Background(), args.WorkDir, args.Config)
	if err != nil {
		return err
	}
	p.store = st
	p.eng = eng
	return nil
}

func (p *pluginServer) Kinds(_ struct{}, reply *[]string) error {
	*reply = p.eng.RegisteredKinds()
	return nil
}

func (p *pluginServer) Plan(args PlanArgs, reply *Diff) error {
	items, err := p.eng.Plan(context.Background(), []ResourceManifest{args.Manifest})
	if err != nil {
		return err
	}
	if len(items) > 0 {
		*reply = items[0].Diff
	}
	return nil
}

func (p *pluginServer) Apply(args PlanArgs, reply *ApplyResp) error {
	rec, ok := p.eng.LookupReconciler(args.Manifest.Kind)
	if !ok {
		return fmt.Errorf("unsupported resource kind %q", args.Manifest.Kind)
	}
	out, err := rec.Apply(context.Background(), args.Manifest)
	if err != nil {
		return err
	}
	reply.Outputs = out
	return nil
}

func (p *pluginServer) Destroy(args PlanArgs, _ *struct{}) error {
	rec, ok := p.eng.LookupReconciler(args.Manifest.Kind)
	if !ok {
		return fmt.Errorf("unsupported resource kind %q", args.Manifest.Kind)
	}
	return rec.Destroy(context.Background(), args.Manifest)
}

func (p *pluginServer) Adopt(args AdoptArgs, reply *AdoptResp) error {
	rec, ok := p.eng.LookupReconciler(args.Kind)
	if !ok {
		return fmt.Errorf("unsupported resource kind %q", args.Kind)
	}
	adopter, ok := rec.(Adopter)
	if !ok {
		return fmt.Errorf("resource kind %q does not support adopt", args.Kind)
	}
	m, out, err := adopter.Adopt(context.Background(), args.Name, args.CloudID)
	if err != nil {
		return err
	}
	reply.Manifest = m
	reply.Outputs = out
	return nil
}

func (p *pluginServer) StoreLocation(_ struct{}, reply *string) error {
	*reply = p.store.Location()
	return nil
}

func (p *pluginServer) StoreRead(name string, reply *[]byte) error {
	b, err := p.store.ReadFile(context.Background(), name)
	if err != nil {
		return err
	}
	*reply = b
	return nil
}

func (p *pluginServer) StoreWrite(args FileArgs, _ *struct{}) error {
	return p.store.WriteFile(context.Background(), args.Name, args.Data)
}

func (p *pluginServer) StoreList(suffix string, reply *[]string) error {
	files, err := p.store.ListFiles(context.Background(), suffix)
	if err != nil {
		return err
	}
	*reply = files
	return nil
}

func (p *pluginServer) StoreLock(args LockArgs, _ *struct{}) error {
	return p.store.AcquireLock(context.Background(), args.Info)
}

func (p *pluginServer) StoreUnlock(_ struct{}, _ *struct{}) error {
	return p.store.ReleaseLock(context.Background())
}

// Serve runs the provider plugin RPC loop over stdin/stdout.
func Serve(setup ProviderSetupFunc) error {
	srv := rpc.NewServer()
	if err := srv.RegisterName("Plugin", &pluginServer{setup: setup}); err != nil {
		return err
	}
	srv.ServeConn(stdioConn{ReadCloser: os.Stdin, WriteCloser: os.Stdout})
	return nil
}
