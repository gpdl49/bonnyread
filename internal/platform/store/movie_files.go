package store

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
)

// FileTransfer is how an import placed a file (06-import.md IMP-055). The
// zero value records nothing.
type FileTransfer struct {
	Method    catalogfile.Transfer
	SourceKey string
}

func (transfer FileTransfer) Apply(create *ent.CatalogFileCreate) *ent.CatalogFileCreate {
	if transfer.Method != "" {
		create.SetTransfer(transfer.Method)
	}
	if transfer.SourceKey != "" {
		create.SetTransferSourceKey(transfer.SourceKey)
	}
	return create
}

func (transfer FileTransfer) apply(create *ent.CatalogFileCreate) *ent.CatalogFileCreate {
	return transfer.Apply(create)
}
