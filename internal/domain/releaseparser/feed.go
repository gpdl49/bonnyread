package releaseparser

import "context"

type feedEngineKey struct{}

type parseResult[T any] struct {
	value T
	err   error
}

// WithFeedCache shares release-name parses between read-side evaluation and
// commit revalidation. One RSS worker owns the cache and uses it serially.
func WithFeedCache(ctx context.Context, engine Engine) (context.Context, Engine) {
	cached := &feedEngine{Engine: engine, movies: map[string]parseResult[MovieRelease]{}, tv: map[string]parseResult[TVReleaseFacts]{}}
	return context.WithValue(ctx, feedEngineKey{}, cached), cached
}

func FeedEngine(ctx context.Context, engine Engine) Engine {
	if cached, ok := ctx.Value(feedEngineKey{}).(*feedEngine); ok {
		return cached
	}
	return engine
}

type feedEngine struct {
	Engine
	movies map[string]parseResult[MovieRelease]
	tv     map[string]parseResult[TVReleaseFacts]
}

func (e *feedEngine) ParseMovie(name string) (MovieRelease, error) {
	cache, ok := e.movies[name]
	if !ok {
		cache.value, cache.err = e.Engine.ParseMovie(name)
		e.movies[name] = cache
	}
	return cache.value, cache.err
}

func (e *feedEngine) ParseTVRelease(name string) (TVReleaseFacts, error) {
	cache, ok := e.tv[name]
	if !ok {
		cache.value, cache.err = e.Engine.ParseTVRelease(name)
		e.tv[name] = cache
	}
	return cache.value, cache.err
}
