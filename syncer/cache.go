package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// missTTL is how long a title with no AniList match is left alone before it
// is searched for again.
const missTTL = 7 * 24 * time.Hour

type cached struct {
	ID int       `json:"id"`
	At time.Time `json:"at"`
}

// Cache remembers which AniList entry a title search found, including that it
// found nothing, so each title is searched for once.
type Cache struct {
	mu      sync.Mutex
	path    string
	entries map[string]cached
	now     func() time.Time
}

// OpenCache loads the cache stored at path. A missing file is an empty cache,
// and an empty path keeps the cache in memory only.
func OpenCache(path string) (*Cache, error) {
	c := &Cache{path: path, entries: map[string]cached{}, now: time.Now}
	if path == "" {
		return c, nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- the path is operator configuration
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read cache: %w", err)
	}
	if err := json.Unmarshal(data, &c.entries); err != nil {
		return nil, fmt.Errorf("parse cache %s: %w", path, err)
	}
	return c, nil
}

// Get returns the AniList ID cached for key. An ID of zero means a search
// found nothing recently.
func (c *Cache) Get(key string) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || (e.ID == 0 && c.now().Sub(e.At) > missTTL) {
		return 0, false
	}
	return e.ID, true
}

// Put records the search result for key and writes the cache to disk.
func (c *Cache) Put(key string, id int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cached{ID: id, At: c.now().UTC()}
	if c.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return fmt.Errorf("encode cache: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".cache-*")
	if err != nil {
		return fmt.Errorf("write cache: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write cache: %w", err), tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write cache: %w", err)
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		return fmt.Errorf("write cache: %w", err)
	}
	return nil
}
