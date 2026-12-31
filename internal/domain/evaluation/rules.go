package evaluation

import (
	"context"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type profileRuleKey struct {
	domain  string
	id      int64
	version int64
}

// CompiledRules keeps the reusable policy of one committed generation. A
// running evaluation retains its own immutable compiled profile after a swap.
type CompiledRules struct {
	mu         sync.Mutex
	generation int64
	profiles   map[profileRuleKey]*evaluate.Compiled
}

type compiledRulesKey struct{}

func WithCompiledRules(ctx context.Context, rules *CompiledRules) context.Context {
	return context.WithValue(ctx, compiledRulesKey{}, rules)
}

func CompileProfileForDomain(ctx context.Context, engine releaseparser.Engine, client *ent.Client, row *ent.QualityProfile, domain string) (*evaluate.Compiled, error) {
	rules, ok := ctx.Value(compiledRulesKey{}).(*CompiledRules)
	if !ok {
		return compileProfileForDomain(ctx, engine, client, row, domain)
	}
	generation, err := ProfileGeneration(ctx, client)
	if err != nil {
		return nil, err
	}
	if generation == 0 {
		return compileProfileForDomain(ctx, engine, client, row, domain)
	}
	key := profileRuleKey{domain: domain, id: row.ID, version: row.Version}
	rules.mu.Lock()
	var cached *evaluate.Compiled
	if generation == rules.generation {
		cached = rules.profiles[key]
	}
	rules.mu.Unlock()
	if cached != nil {
		return cached.WithEngine(engine), nil
	}

	// Keep request-scoped parser caches out of the shared rules.
	compiled, err := compileProfileForDomain(ctx, nil, client, row, domain)
	if err != nil {
		return nil, err
	}
	rules.mu.Lock()
	if generation > rules.generation {
		rules.generation = generation
		rules.profiles = make(map[profileRuleKey]*evaluate.Compiled)
	}
	if generation == rules.generation {
		rules.profiles[key] = compiled
	}
	rules.mu.Unlock()
	return compiled.WithEngine(engine), nil
}
