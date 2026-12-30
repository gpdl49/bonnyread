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
	cached := &feedEngine{Engine: engine, movies: map[string]parseResult[MovieRelease]{}, tv: map[string]parseResult[TVReleaseFacts]{},
		tvStructure: map[string]parseResult[TVRelease]{}, daily: map[dailyMatchKey]dailyMatch{}}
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
	movies      map[string]parseResult[MovieRelease]
	tv          map[string]parseResult[TVReleaseFacts]
	tvStructure map[string]parseResult[TVRelease]
	daily       map[dailyMatchKey]dailyMatch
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

func (e *feedEngine) ParseTV(name string) (TVRelease, error) {
	if facts, ok := e.tv[name]; ok && facts.err == nil && facts.value.Structure.Name != "" {
		return facts.value.Structure, nil
	}
	cache, ok := e.tvStructure[name]
	if !ok {
		cache.value, cache.err = e.Engine.ParseTV(name)
		e.tvStructure[name] = cache
	}
	return cache.value, cache.err
}

type dailyMatchKey struct {
	release, series, airDate string
	year                     int
}

type dailyMatch struct {
	offset int
	ok     bool
}

func (e *feedEngine) MatchTVDailyEpisode(release, series, airDate string, seriesYear ...int) (int, bool) {
	key := dailyMatchKey{release: release, series: series, airDate: airDate}
	if len(seriesYear) > 0 {
		key.year = seriesYear[0]
	}
	match, ok := e.daily[key]
	if !ok {
		match.offset, match.ok = e.Engine.MatchTVDailyEpisode(release, series, airDate, seriesYear...)
		e.daily[key] = match
	}
	return match.offset, match.ok
}
