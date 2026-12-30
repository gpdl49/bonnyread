package compositionfixture

import "github.com/gpdl49/bonnyread/internal/platform/registry"

type Module struct{}

func (*Module) Name() string { return "composition_fixture" }

func (*Module) Register(*registry.Registrar) error { return nil }
