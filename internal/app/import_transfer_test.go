package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// methodRoots imports with a fixed transfer order.
type methodRoots struct {
	mediaRoots
	methods []placement.Method
}

func (roots methodRoots) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	effect.Methods = roots.methods
	return roots.mediaRoots.Commit(ctx, effect)
}

// linkImports makes imports hardlink as on a filesystem without reflink, for
// tests of the seeding hardlink guard. Test directories may be on a
// filesystem that reflinks, which the retain order tries first.
func linkImports(app *App) {
	app.files = methodRoots{mediaRoots: app.files, methods: []placement.Method{placement.MethodHardlink, placement.MethodCopy}}
}

type torrentRoots interface {
	TorrentFile(string, string, string) (string, error)
	BlackholeEntry(string, string, string) (string, error)
}

func (roots methodRoots) TorrentFile(content, category, marker string) (string, error) {
	return roots.mediaRoots.(torrentRoots).TorrentFile(content, category, marker)
}

func (roots methodRoots) BlackholeEntry(completed, content, marker string) (string, error) {
	return roots.mediaRoots.(torrentRoots).BlackholeEntry(completed, content, marker)
}
