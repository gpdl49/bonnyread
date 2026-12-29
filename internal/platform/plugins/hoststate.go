package plugins

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

const (
	defaultKVQuotaKB = 1024
	maxKeyBytes      = 256
	maxLogBytes      = 4096
	// DefaultNodeCacheBytes bounds cache_set across all configurations on a node.
	DefaultNodeCacheBytes = 64 << 20
	maxCacheEntryBytes    = 1 << 20
)

type keyRequest struct {
	Key string `json:"key"`
}

type putRequest struct {
	Key   string `json:"key"`
	Value []byte `json:"value"`
	TTLMS int64  `json:"ttl_ms"`
}

type valueResponse struct {
	Found bool   `json:"found"`
	Value []byte `json:"value,omitempty"`
}

func validKey(key string) error {
	switch {
	case key == "" || len(key) > maxKeyBytes || !utf8.ValidString(key):
		return fmt.Errorf("key must be 1 to %d bytes of UTF-8", maxKeyBytes)
	case strings.HasPrefix(key, reservedKVPrefix):
		return fmt.Errorf("keys starting with %q are reserved", reservedKVPrefix)
	}
	return nil
}

func (e *hostEnv) kvQuotaBytes() (int64, error) {
	kv := e.caps().KV
	if kv == nil {
		return 0, notGranted("kv", "capability kv")
	}
	quota := kv.QuotaKB
	if quota == 0 {
		quota = defaultKVQuotaKB
	}
	if e.KV == nil {
		return 0, fmt.Errorf("%w: kv", ErrUnavailable)
	}
	return int64(quota) << 10, nil
}

func callKVGet(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	if _, err := e.kvQuotaBytes(); err != nil {
		return nil, err
	}
	var req keyRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := validKey(req.Key); err != nil {
		return nil, err
	}
	value, ok, err := e.KV.Get(ctx, req.Key)
	if err != nil {
		return nil, fmt.Errorf("kv_get: %w", err)
	}
	return valueResponse{Found: ok, Value: value}, nil
}

func callKVPut(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	quota, err := e.kvQuotaBytes()
	if err != nil {
		return nil, err
	}
	var req putRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := validKey(req.Key); err != nil {
		return nil, err
	}
	if req.TTLMS < 0 {
		return nil, errors.New("ttl_ms must not be negative")
	}
	var expires time.Time
	if req.TTLMS > 0 {
		expires = e.Now().Add(time.Duration(req.TTLMS) * time.Millisecond)
	}
	if req.Value == nil {
		req.Value = []byte{}
	}
	if err := e.KV.Put(ctx, req.Key, req.Value, expires, quota); err != nil {
		return nil, fmt.Errorf("kv_put: %w", err)
	}
	return struct{}{}, nil
}

func callKVDelete(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	if _, err := e.kvQuotaBytes(); err != nil {
		return nil, err
	}
	var req keyRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := validKey(req.Key); err != nil {
		return nil, err
	}
	if err := e.KV.Delete(ctx, req.Key); err != nil {
		return nil, fmt.Errorf("kv_delete: %w", err)
	}
	return struct{}{}, nil
}

func callCacheGet(_ context.Context, e *hostEnv, request []byte) (any, error) {
	if e.Cache == nil {
		return nil, fmt.Errorf("%w: cache", ErrUnavailable)
	}
	var req keyRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := validKey(req.Key); err != nil {
		return nil, err
	}
	value, ok := e.Cache.get(e.ConfigID, req.Key, e.Now())
	return valueResponse{Found: ok, Value: value}, nil
}

func callCacheSet(_ context.Context, e *hostEnv, request []byte) (any, error) {
	if e.Cache == nil {
		return nil, fmt.Errorf("%w: cache", ErrUnavailable)
	}
	var req putRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := validKey(req.Key); err != nil {
		return nil, err
	}
	if req.TTLMS <= 0 {
		return nil, errors.New("cache_set requires a positive ttl_ms")
	}
	if len(req.Value) > maxCacheEntryBytes {
		return nil, errors.New("cache value exceeds 1 MiB")
	}
	e.Cache.set(e.ConfigID, req.Key, req.Value, e.Now().Add(time.Duration(req.TTLMS)*time.Millisecond))
	return struct{}{}, nil
}

// callSettings returns only this configuration's settings and declared
// credentials (PLT-147, PLT-148).
func callSettings(_ context.Context, e *hostEnv, _ []byte) (any, error) {
	if len(e.Settings) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return e.Settings, nil
}

func callSessionGet(ctx context.Context, e *hostEnv, _ []byte) (any, error) {
	if e.Manifest.Kind != bundle.Indexer {
		return nil, notGranted("session_get", "kind indexer")
	}
	if e.Session == nil {
		return nil, fmt.Errorf("%w: session", ErrUnavailable)
	}
	value, err := e.Session.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("session_get: %w", err)
	}
	if len(value) == 0 {
		return json.RawMessage(`null`), nil
	}
	return value, nil
}

func callSessionSet(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	if e.Manifest.Kind != bundle.Indexer {
		return nil, notGranted("session_set", "kind indexer")
	}
	if e.Session == nil {
		return nil, fmt.Errorf("%w: session", ErrUnavailable)
	}
	var req struct {
		Value json.RawMessage `json:"value"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if err := e.Session.Set(ctx, req.Value); err != nil {
		return nil, fmt.Errorf("session_set: %w", err)
	}
	return struct{}{}, nil
}

func callCaptcha(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	if !e.caps().Captcha {
		return nil, notGranted("captcha_solve", "capability captcha")
	}
	if e.Captcha == nil {
		return nil, fmt.Errorf("%w: captcha solver", ErrUnavailable)
	}
	var req struct {
		Kind    string `json:"kind"`
		SiteKey string `json:"site_key"`
		PageURL string `json:"page_url"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	token, err := e.Captcha.Solve(ctx, req.Kind, req.SiteKey, req.PageURL)
	if err != nil {
		return nil, fmt.Errorf("captcha_solve: %w", err)
	}
	return map[string]string{"token": token}, nil
}

func callLog(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	var req struct {
		Level string `json:"level"`
		Msg   string `json:"msg"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	var level slog.Level
	switch req.Level {
	case "debug":
		level = slog.LevelDebug
	case "info", "":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return nil, errors.New("level must be debug, info, warn or error")
	}
	if !e.log.allow() {
		// Dropping is the rate limit; the guest need not handle it.
		return map[string]bool{"dropped": true}, nil
	}
	msg := req.Msg
	if len(msg) > maxLogBytes {
		msg = strings.ToValidUTF8(msg[:maxLogBytes], "") + "…"
	}
	e.Logger.Log(ctx, level, msg, "source", "plugin")
	return map[string]bool{"dropped": false}, nil
}

// NodeCache is the per-node bounded LRU behind cache_get and cache_set,
// namespaced by plug-in configuration (PLT-147). It is safe for concurrent
// use; create one per process.
type NodeCache struct {
	mu    sync.Mutex
	limit int
	size  int
	order *list.List
	items map[string]*list.Element
}

type cacheEntry struct {
	key     string
	value   []byte
	expires time.Time
}

// NewNodeCache returns a cache holding at most limit bytes of values.
func NewNodeCache(limit int) *NodeCache {
	if limit <= 0 {
		limit = DefaultNodeCacheBytes
	}
	return &NodeCache{limit: limit, order: list.New(), items: map[string]*list.Element{}}
}

func (c *NodeCache) get(namespace, key string, now time.Time) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.items[namespace+"\x00"+key]
	if !ok {
		return nil, false
	}
	entry := element.Value.(*cacheEntry)
	if !now.Before(entry.expires) {
		c.remove(element)
		return nil, false
	}
	c.order.MoveToFront(element)
	return append([]byte(nil), entry.value...), true
}

func (c *NodeCache) set(namespace, key string, value []byte, expires time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	full := namespace + "\x00" + key
	if element, ok := c.items[full]; ok {
		c.remove(element)
	}
	entry := &cacheEntry{key: full, value: append([]byte(nil), value...), expires: expires}
	c.items[full] = c.order.PushFront(entry)
	c.size += len(entry.value) + len(full)
	for c.size > c.limit && c.order.Len() > 0 {
		c.remove(c.order.Back())
	}
}

// Purge drops every entry of one configuration, for example on upgrade.
func (c *NodeCache) Purge(namespace string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := namespace + "\x00"
	for key, element := range c.items {
		if strings.HasPrefix(key, prefix) {
			c.remove(element)
		}
	}
}

func (c *NodeCache) remove(element *list.Element) {
	entry := element.Value.(*cacheEntry)
	c.order.Remove(element)
	delete(c.items, entry.key)
	c.size -= len(entry.value) + len(entry.key)
}

// MemoryKV is an in-memory KVStore for tests and the conformance kit.
type MemoryKV struct {
	mu     sync.Mutex
	values map[string]memoryValue
	Now    func() time.Time
}

type memoryValue struct {
	value   []byte
	expires time.Time
}

func NewMemoryKV() *MemoryKV { return &MemoryKV{values: map[string]memoryValue{}, Now: time.Now} }

func (m *MemoryKV) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[key]
	if !ok || (!v.expires.IsZero() && !m.Now().Before(v.expires)) {
		return nil, false, nil
	}
	return append([]byte(nil), v.value...), true, nil
}

func (m *MemoryKV) Put(_ context.Context, key string, value []byte, expires time.Time, quota int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if quota > 0 {
		used := int64(len(key) + len(value))
		now := m.Now()
		for k, v := range m.values {
			if k == key || strings.HasPrefix(k, reservedKVPrefix) || (!v.expires.IsZero() && !now.Before(v.expires)) {
				continue
			}
			used += int64(len(k) + len(v.value))
		}
		if used > quota {
			return ErrKVQuota
		}
	}
	m.values[key] = memoryValue{append([]byte(nil), value...), expires}
	return nil
}

func (m *MemoryKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}
