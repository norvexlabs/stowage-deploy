package store

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

// Memory is a Store in memory: the tests' store.
type Memory struct {
	mu   sync.Mutex
	objs map[string][]byte
	// Fail, when set, is returned by every call: a store that cannot be reached.
	Fail error
}

func NewMemory() *Memory { return &Memory{objs: map[string][]byte{}} }

func (m *Memory) Describe() string { return "memory://" }

func (m *Memory) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, m.Fail
	}
	b, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	return append([]byte(nil), b...), nil
}

func (m *Memory) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	m.objs[key] = append([]byte(nil), data...)
	return nil
}

func (m *Memory) GetTo(ctx context.Context, key string, w io.Writer) error {
	b, err := m.Get(ctx, key)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// PutFrom reads r whole, then stores it only when it held exactly size bytes.
func (m *Memory) PutFrom(ctx context.Context, key string, r io.Reader, size int64) error {
	m.mu.Lock()
	fail := m.Fail
	m.mu.Unlock()
	if fail != nil {
		return fail
	}
	b, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if int64(len(b)) != size {
		return fmt.Errorf("%s: its reader held %s bytes, not %d", key, held(int64(len(b)), size), size)
	}
	return m.Put(ctx, key, b)
}

// PutNew checks and writes under one lock: one writer wins, as the store's conditional create.
func (m *Memory) PutNew(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if _, ok := m.objs[key]; ok {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}
	m.objs[key] = append([]byte(nil), data...)
	return nil
}

func (m *Memory) Purge(ctx context.Context, key string) error { return m.Delete(ctx, key) }

func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	delete(m.objs, key)
	return nil
}

func (m *Memory) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, m.Fail
	}
	var keys []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}
