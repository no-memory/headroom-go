// Package ccr provides the Compress-Cache-Retrieve store for reversible compression.
//
// When content is compressed, the original is cached by content hash.
// A <<ccr:HASH>> marker is injected so the model can retrieve the full
// original content on demand via a headroom_retrieve tool call.
package ccr

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// Store is the CCR storage backend.
type Store interface {
	// Put stores original content under its hash key with a TTL.
	// If the key already exists, TTL is extended.
	Put(hash string, original []byte, ttl time.Duration) error
	// Get retrieves original content by hash key.
	// Returns nil, nil if not found or expired.
	Get(hash string) ([]byte, error)
	// PurgeExpired removes expired entries and returns the count removed.
	PurgeExpired() (int, error)
	// Close releases resources.
	Close() error
}

// ComputeKey returns the CCR hash key for content.
// Uses SHA-256 truncated to 16 hex chars (matching the Rust/Python impl).
func ComputeKey(content []byte) string {
	h := sha256.Sum256(content)
	return hex.EncodeToString(h[:8]) // first 8 bytes = 16 hex chars
}

// MemoryStore is an in-memory CCR store for testing and single-process use.
type MemoryStore struct {
	mu    sync.RWMutex
	store map[string]memoryEntry
}

type memoryEntry struct {
	data   []byte
	expiry time.Time
}

// NewMemoryStore creates a new in-memory CCR store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{store: make(map[string]memoryEntry)}
}

func (s *MemoryStore) Put(hash string, original []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store[hash] = memoryEntry{
		data:   cloneBytes(original),
		expiry: time.Now().Add(ttl),
	}
	return nil
}

func (s *MemoryStore) Get(hash string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.store[hash]
	if !ok || time.Now().After(entry.expiry) {
		return nil, nil
	}
	return cloneBytes(entry.data), nil
}

func (s *MemoryStore) PurgeExpired() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	count := 0
	for k, v := range s.store {
		if now.After(v.expiry) {
			delete(s.store, k)
			count++
		}
	}
	return count, nil
}

func (s *MemoryStore) Close() error { return nil }

// SQLiteStore is a persistent CCR store backed by SQLite.
// Uses WAL mode for concurrent reads.
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore opens or creates a SQLite CCR database at path.
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	db, err := sql.Open("sqlite3", path+"?_journal_mode=WAL")
	if err != nil {
		return nil, fmt.Errorf("ccr: open sqlite: %w", err)
	}

	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ccr_entries (
			hash TEXT PRIMARY KEY,
			original BLOB NOT NULL,
			expires_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_ccr_expires ON ccr_entries(expires_at);
	`); err != nil {
		db.Close()
		return nil, fmt.Errorf("ccr: migrate: %w", err)
	}

	return &SQLiteStore{db: db}, nil
}

func (s *SQLiteStore) Put(hash string, original []byte, ttl time.Duration) error {
	expires := time.Now().Add(ttl).Unix()
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO ccr_entries (hash, original, expires_at) VALUES (?, ?, ?)`,
		hash, original, expires,
	)
	return err
}

func (s *SQLiteStore) Get(hash string) ([]byte, error) {
	var data []byte
	var expires int64
	err := s.db.QueryRow(
		`SELECT original, expires_at FROM ccr_entries WHERE hash = ?`, hash,
	).Scan(&data, &expires)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if time.Now().Unix() > expires {
		return nil, nil
	}
	return data, nil
}

func (s *SQLiteStore) PurgeExpired() (int, error) {
	res, err := s.db.Exec(`DELETE FROM ccr_entries WHERE expires_at < ?`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
