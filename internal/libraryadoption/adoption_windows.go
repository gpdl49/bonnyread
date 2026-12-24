package libraryadoption

import "context"

// Library retains whether a catalog contains adoption roots so writes and
// scans can be refused even when the roots came from an existing database.
type Library struct {
	hasRoots bool
}

func Open(_ context.Context, roots []string, _ ...string) (*Library, error) {
	if len(roots) != 0 {
		return nil, ErrUnsupported
	}
	return &Library{}, nil
}

func (*Library) WithRegisteredRoots(roots []RegisteredRoot, _ []string) *Library {
	return &Library{hasRoots: len(roots) != 0}
}

func (lib *Library) Scan(context.Context) (Result, error) {
	if lib != nil && lib.hasRoots {
		return Result{}, ErrUnsupported
	}
	return Result{}, nil
}

func (*Library) Current(context.Context, Candidate) bool { return false }

func (lib *Library) CheckWrite(context.Context, string) error {
	if lib != nil && lib.hasRoots {
		return ErrUnsupported
	}
	return nil
}
