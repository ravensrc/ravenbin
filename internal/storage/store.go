// Package storage is ravenbin's embedded storage engine: a sharded in-memory
// index, a byte-bounded LRU cache, an S2-compressed atomic disk store and a
// min-heap TTL reaper.
package storage

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const shardCount = 32

var (
	ErrNotFound  = errors.New("paste not found")
	ErrForbidden = errors.New("invalid delete token")
	ErrFull      = errors.New("storage limit reached")
	ErrEmpty     = errors.New("empty paste")
)

// Options configures a Store.
type Options struct {
	Dir             string
	CacheBytes      int64
	MaxPasteBytes   int
	MaxStorageBytes int64
	Deduplicate     bool
	Logger          *slog.Logger
}

// Meta describes a stored paste.
type Meta struct {
	Key       string
	CreatedAt time.Time
	ExpiresAt time.Time
	Size      int64 // uncompressed bytes
	Hash      [sha256.Size]byte
	Burn      bool
}

// PutOptions controls a single upload.
type PutOptions struct {
	TTL  time.Duration
	Burn bool
}

// PutResult is the outcome of an upload. DeleteToken is empty when
// Deduplicated is true: the original uploader's secret is never re-issued.
type PutResult struct {
	Meta
	DeleteToken  string
	Deduplicated bool
}

// Content is a paste payload. Call Release once Data is no longer needed, and
// do not modify Data: it may be shared with the cache.
type Content struct {
	Meta Meta
	Data []byte
	buf  *[]byte
}

// Release returns any pooled memory.
func (c *Content) Release() {
	if c.buf != nil {
		putBuf(c.buf)
		c.buf, c.Data = nil, nil
	}
}

// Stats is a snapshot of storage usage.
type Stats struct {
	ActivePastes int64 `json:"active_pastes"`
	RawBytes     int64 `json:"raw_bytes"`
	StoredBytes  int64 `json:"stored_bytes"`
	CacheBytes   int64 `json:"cache_bytes"`
	CacheEntries int64 `json:"cache_entries"`
}

// entry is immutable once published in the index.
type entry struct {
	Meta
	tokenHash [sha256.Size]byte
	diskSize  int64
	expiry    *expiryItem
}

type shard struct {
	mu sync.RWMutex
	m  map[string]*entry
}

type dedupeShard struct {
	upload sync.Mutex
	mu     sync.Mutex
	m      map[[sha256.Size]byte]string // content hash -> key
}

// Store is safe for concurrent use.
type Store struct {
	dir         string
	generateKey func() (string, error)
	maxPaste    int
	maxStorage  int64
	reserved    atomic.Int64
	log         *slog.Logger
	seed        maphash.Seed
	shards      [shardCount]shard
	dedupe      *[shardCount]dedupeShard // nil when disabled
	cache       *cache
	reaper      *reaper

	count, rawBytes, diskBytes atomic.Int64
}

// Open creates the data directory, rebuilds the index from disk and starts the
// expiry reaper.
func Open(o Options) (*Store, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	s := &Store{
		dir:         o.Dir,
		generateKey: newKey,
		maxPaste:    o.MaxPasteBytes,
		maxStorage:  o.MaxStorageBytes,
		log:         o.Logger,
		seed:        maphash.MakeSeed(),
		cache:       newCache(o.CacheBytes, o.MaxPasteBytes),
	}
	for i := range s.shards {
		s.shards[i].m = make(map[string]*entry)
	}
	if o.Deduplicate {
		s.dedupe = new([shardCount]dedupeShard)
		for i := range s.dedupe {
			s.dedupe[i].m = make(map[[sha256.Size]byte]string)
		}
	}
	s.reaper = newReaper(s.expire)
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("load index: %w", err)
	}
	s.reserved.Add(s.diskBytes.Load())
	go s.reaper.run()
	return s, nil
}

// Close stops the reaper. Stored data stays on disk.
func (s *Store) Close() { s.reaper.close() }

// Put stores data. It does not retain the slice.
func (s *Store) Put(data []byte, o PutOptions) (PutResult, error) {
	if len(data) == 0 {
		return PutResult{}, ErrEmpty
	}
	if len(data) > maxPasteSize || s.maxPaste > 0 && len(data) > s.maxPaste {
		return PutResult{}, errors.New("paste too large")
	}
	if o.TTL <= 0 {
		return PutResult{}, errors.New("ttl must be positive")
	}
	hash := sha256.Sum256(data)
	if !o.Burn && s.dedupe != nil {
		lock := &s.dedupe[hash[0]%shardCount].upload
		lock.Lock()
		defer lock.Unlock()
	}
	now := time.Now()
	if now.Add(o.TTL).UnixNano() <= now.UnixNano() {
		return PutResult{}, errors.New("expiry out of range")
	}
	if !o.Burn {
		if e := s.findDuplicate(hash, int64(len(data)), now, o.TTL); e != nil {
			return PutResult{Meta: e.Meta, Deduplicated: true}, nil
		}
	}

	token, err := newToken()
	if err != nil {
		return PutResult{}, err
	}
	e := &entry{
		Meta: Meta{
			CreatedAt: now,
			ExpiresAt: now.Add(o.TTL),
			Size:      int64(len(data)),
			Hash:      hash,
			Burn:      o.Burn,
		},
		tokenHash: sha256.Sum256([]byte(token)),
	}
	for range 8 {
		e.Key, err = s.generateKey()
		if err != nil {
			return PutResult{}, err
		}
		if !ValidKey(e.Key) {
			return PutResult{}, errors.New("invalid generated key")
		}
		if s.lookup(e.Key) != nil {
			continue
		}
		e.diskSize, err = s.writeFile(e, data)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return PutResult{}, fmt.Errorf("persist paste: %w", err)
		}
		s.insert(e)
		return PutResult{Meta: e.Meta, DeleteToken: token}, nil
	}
	return PutResult{}, errors.New("could not allocate a unique key")
}

// Stat returns metadata without reading (or burning) the paste.
func (s *Store) Stat(key string) (Meta, error) {
	e := s.lookup(key)
	if e == nil {
		return Meta{}, ErrNotFound
	}
	return e.Meta, nil
}

// Get returns the payload. For a burn-after-read paste exactly one caller
// succeeds and the file is removed before Get returns.
func (s *Store) Get(key string) (Content, error) {
	e := s.lookup(key)
	if e == nil {
		return Content{}, ErrNotFound
	}
	if e.Burn {
		return s.consume(e)
	}
	if data, ok := s.cache.get(key); ok {
		return Content{Meta: e.Meta, Data: data}, nil
	}
	cacheable := s.cache.fits(e.Size)
	c, err := s.readFile(e, cacheable)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Content{}, ErrNotFound // deleted concurrently
		}
		return Content{}, err
	}
	if cacheable {
		s.cache.put(key, c.Data)
		if s.lookup(key) == nil { // lost a race with delete or expiry
			s.cache.remove(key)
		}
	}
	return c, nil
}

// consume claims a burn paste by removing it from the index (only one caller
// can win), reads it, then unlinks the file before handing back the data.
func (s *Store) consume(e *entry) (Content, error) {
	if !s.detach(e) {
		return Content{}, ErrNotFound
	}
	c, err := s.readFile(e, false)
	if errors.Is(err, fs.ErrNotExist) {
		s.reserved.Add(-e.diskSize)
		return Content{}, ErrNotFound
	}
	if err == nil {
		err = s.removeFile(e.Key, true)
	}
	if err != nil {
		// Nothing was revealed, so keep the paste for a later attempt.
		c.Release()
		s.restore(e)
		return Content{}, fmt.Errorf("burn %s: %w", e.Key, err)
	}
	s.reserved.Add(-e.diskSize)
	return c, nil
}

// Delete removes a paste if token matches its delete token.
func (s *Store) Delete(key, token string) error {
	e := s.lookup(key)
	if e == nil {
		return ErrNotFound
	}
	sum := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(sum[:], e.tokenHash[:]) != 1 {
		return ErrForbidden
	}
	if !s.detach(e) {
		return ErrNotFound
	}
	if err := s.removeFile(key, true); err != nil {
		s.restore(e)
		return fmt.Errorf("delete %s: %w", key, err)
	}
	s.reserved.Add(-e.diskSize)
	return nil
}

// Stats reports current usage.
func (s *Store) Stats() Stats {
	cb, ce := s.cache.usage()
	return Stats{
		ActivePastes: s.count.Load(),
		RawBytes:     s.rawBytes.Load(),
		StoredBytes:  s.diskBytes.Load(),
		CacheBytes:   cb,
		CacheEntries: ce,
	}
}

func (s *Store) shardFor(key string) *shard {
	return &s.shards[maphash.String(s.seed, key)%shardCount]
}

// lookup returns the live entry for key, or nil. Invalid keys never reach the
// map or the filesystem.
func (s *Store) lookup(key string) *entry {
	if !ValidKey(key) {
		return nil
	}
	sh := s.shardFor(key)
	sh.mu.RLock()
	e := sh.m[key]
	sh.mu.RUnlock()
	if e == nil || !time.Now().Before(e.ExpiresAt) {
		return nil
	}
	return e
}

func (s *Store) insert(e *entry) {
	e.expiry = &expiryItem{key: e.Key, at: e.ExpiresAt, index: -1}
	sh := s.shardFor(e.Key)
	sh.mu.Lock()
	sh.m[e.Key] = e
	sh.mu.Unlock()

	s.count.Add(1)
	s.rawBytes.Add(e.Size)
	s.diskBytes.Add(e.diskSize)
	if s.dedupe != nil && !e.Burn {
		d := &s.dedupe[e.Hash[0]%shardCount]
		d.mu.Lock()
		d.m[e.Hash] = e.Key
		d.mu.Unlock()
	}
	s.reaper.add(e.expiry)
}

// restore re-publishes a detached entry after a failed disk operation.
func (s *Store) restore(e *entry) {
	clone := *e
	s.insert(&clone)
}

// detach removes e from every in-memory structure. It reports false if another
// goroutine got there first.
func (s *Store) detach(e *entry) bool {
	sh := s.shardFor(e.Key)
	sh.mu.Lock()
	if sh.m[e.Key] != e {
		sh.mu.Unlock()
		return false
	}
	delete(sh.m, e.Key)
	sh.mu.Unlock()

	s.count.Add(-1)
	s.rawBytes.Add(-e.Size)
	s.diskBytes.Add(-e.diskSize)
	if s.dedupe != nil {
		d := &s.dedupe[e.Hash[0]%shardCount]
		d.mu.Lock()
		if d.m[e.Hash] == e.Key {
			delete(d.m, e.Hash)
		}
		d.mu.Unlock()
	}
	s.reaper.remove(e.expiry)
	s.cache.remove(e.Key)
	return true
}

// expire is called by the reaper.
func (s *Store) expire(key string) {
	sh := s.shardFor(key)
	sh.mu.RLock()
	e := sh.m[key]
	sh.mu.RUnlock()
	if e == nil || time.Now().Before(e.ExpiresAt) || !s.detach(e) {
		return
	}
	if err := s.removeFile(key, false); err != nil {
		s.log.Error("remove expired paste", "err", err)
		return
	}
	s.reserved.Add(-e.diskSize)
}

// findDuplicate returns an existing paste with the same content whose expiry
// is no later than requested and at least 90% as far away. Never extending the
// requested lifetime matters: a 1h upload must not resolve to a 30d paste.
func (s *Store) findDuplicate(hash [sha256.Size]byte, size int64, now time.Time, ttl time.Duration) *entry {
	if s.dedupe == nil {
		return nil
	}
	d := &s.dedupe[hash[0]%shardCount]
	d.mu.Lock()
	key, ok := d.m[hash]
	d.mu.Unlock()
	if !ok {
		return nil
	}
	e := s.lookup(key)
	if e == nil || e.Burn || e.Size != size || e.Hash != hash {
		return nil
	}
	want := now.Add(ttl)
	if e.ExpiresAt.After(want) || e.ExpiresAt.Before(want.Add(-ttl/10)) {
		return nil
	}
	return e
}
