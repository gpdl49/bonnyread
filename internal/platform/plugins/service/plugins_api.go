package service

import (
	"context"
	"errors"
	"io"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
)

var (
	ErrUploadIncomplete = errors.New("package upload incomplete")
	ErrUploadTooLarge   = errors.New("package upload too large")
	ErrInvalidTrustKey  = errors.New("invalid minisign public key")
)

func (p *Service) List(ctx context.Context) (trust.Policy, []registry.Plugin, error) {
	rows, err := p.registry.List(ctx)
	return p.registry.Policy, rows, err
}

func (p *Service) Install(ctx context.Context, body io.Reader, allowUnsigned bool, actor string) (registry.InstallResult, error) {
	data, err := io.ReadAll(io.LimitReader(body, bundle.MaxArchiveBytes+1))
	if err != nil {
		return registry.InstallResult{}, ErrUploadIncomplete
	}
	if len(data) > bundle.MaxArchiveBytes {
		return registry.InstallResult{}, ErrUploadTooLarge
	}
	result, err := p.registry.Install(ctx, registry.InstallRequest{
		Name: "upload.bnyplug", Data: data, AllowUnsigned: allowUnsigned, Actor: actor,
	})
	if err == nil {
		p.reconcile(ctx)
	}
	return result, err
}

func (p *Service) Get(ctx context.Context, id string) (registry.Plugin, error) {
	return p.registry.Get(ctx, id)
}

func (p *Service) Delete(ctx context.Context, id string) error {
	err := p.registry.Delete(ctx, id)
	if err == nil {
		p.reconcile(ctx)
	}
	return err
}

func (p *Service) Approve(ctx context.Context, id, actor string, settings approval.QuotaSettings) (registry.Plugin, error) {
	row, err := p.registry.Approve(ctx, id, actor, settings)
	if err == nil {
		p.reconcile(ctx)
	}
	return row, err
}

func (p *Service) SetEnabled(ctx context.Context, id string, enabled bool) (registry.Plugin, error) {
	row, err := p.registry.SetEnabled(ctx, id, enabled, "")
	if err == nil {
		p.reconcile(ctx)
	}
	return row, err
}

func (p *Service) ListTrustKeys(ctx context.Context) ([]registry.TrustKey, error) {
	return p.registry.ListTrustKeys(ctx)
}

func (p *Service) AddTrustKey(ctx context.Context, name, publicKey, actor string) (registry.TrustKey, error) {
	if _, err := trust.ParsePublicKey(publicKey); err != nil {
		return registry.TrustKey{}, ErrInvalidTrustKey
	}
	return p.registry.AddTrustKey(ctx, name, publicKey, actor)
}

func (p *Service) DeleteTrustKey(ctx context.Context, id string) error {
	return p.registry.DeleteTrustKey(ctx, id)
}

// reconcile applies a local change at once. Other nodes follow the event log.
func (p *Service) reconcile(ctx context.Context) {
	_ = p.manager.Reconcile(context.WithoutCancel(ctx))
}
