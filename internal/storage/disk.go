package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/s2"
)

// File layout: a fixed 100-byte header followed by one S2 block.
//
//	0  magic "RVN1"     16 expires (unix ns)  64 delete-token SHA-256
//	4  flags            24 raw size           96 CRC-32 of bytes 0..95
//	8  created (unix ns) 32 content SHA-256
const (
	headerSize = 100
	magic      = "RVN1"
	flagBurn   = 1
	fileExt    = ".s2"
	tmpPrefix  = ".tmp-"

	maxPooled = 16 << 20 // larger buffers are left to the GC
)

var errCorrupt = errors.New("corrupt paste file")

var bufPool = sync.Pool{New: func() any {
	b := make([]byte, 0, 64<<10)
	return &b
}}

// getBuf returns a pooled buffer of length n.
func getBuf(n int) *[]byte {
	p := bufPool.Get().(*[]byte)
	if cap(*p) < n {
		*p = make([]byte, n)
	}
	*p = (*p)[:n]
	return p
}

func putBuf(p *[]byte) {
	if cap(*p) <= maxPooled {
		bufPool.Put(p)
	}
}

// path must only be called with a key that passed ValidKey.
func (s *Store) path(key string) string {
	return filepath.Join(s.dir, key[:2], key+fileExt)
}

func encodeHeader(h []byte, e *entry) {
	copy(h[0:4], magic)
	clear(h[4:8])
	if e.Burn {
		h[4] = flagBurn
	}
	binary.BigEndian.PutUint64(h[8:], uint64(e.CreatedAt.UnixNano()))
	binary.BigEndian.PutUint64(h[16:], uint64(e.ExpiresAt.UnixNano()))
	binary.BigEndian.PutUint64(h[24:], uint64(e.Size))
	copy(h[32:64], e.Hash[:])
	copy(h[64:96], e.tokenHash[:])
	binary.BigEndian.PutUint32(h[96:], crc32.ChecksumIEEE(h[:96]))
}

func decodeHeader(h []byte, key string) (*entry, error) {
	if len(h) < headerSize || string(h[0:4]) != magic ||
		binary.BigEndian.Uint32(h[96:]) != crc32.ChecksumIEEE(h[:96]) {
		return nil, errCorrupt
	}
	e := &entry{Meta: Meta{
		Key:       key,
		Burn:      h[4]&flagBurn != 0,
		CreatedAt: time.Unix(0, int64(binary.BigEndian.Uint64(h[8:]))),
		ExpiresAt: time.Unix(0, int64(binary.BigEndian.Uint64(h[16:]))),
		Size:      int64(binary.BigEndian.Uint64(h[24:])),
	}}
	copy(e.Hash[:], h[32:64])
	copy(e.tokenHash[:], h[64:96])
	return e, nil
}

// writeFile compresses data and publishes it atomically: temp file, then
// rename. Readers never observe a partial file.
func (s *Store) writeFile(e *entry, data []byte) (int64, error) {
	bound := s2.MaxEncodedLen(len(data))
	if bound < 0 {
		return 0, errors.New("paste too large to compress")
	}
	buf := getBuf(headerSize + bound)
	defer putBuf(buf)

	encodeHeader(*buf, e)
	compressed := s2.Encode((*buf)[headerSize:], data)
	out := append((*buf)[:headerSize], compressed...)

	dir := filepath.Dir(s.path(e.Key))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return 0, err
	}
	_, err = tmp.Write(out)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path(e.Key))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, err
	}
	return int64(len(out)), nil
}

// readFile loads and decompresses a payload. With owned set, Data is a fresh
// allocation safe to cache; otherwise it is pooled and must be Released.
func (s *Store) readFile(e *entry, owned bool) (Content, error) {
	f, err := os.Open(s.path(e.Key))
	if err != nil {
		return Content{}, err
	}
	defer f.Close()

	if e.diskSize < headerSize {
		return Content{}, errCorrupt
	}
	src := getBuf(int(e.diskSize))
	defer putBuf(src)
	if _, err := io.ReadFull(f, *src); err != nil {
		return Content{}, fmt.Errorf("%w: %w", errCorrupt, err)
	}
	payload := (*src)[headerSize:]
	if n, err := s2.DecodedLen(payload); err != nil || int64(n) != e.Size {
		return Content{}, errCorrupt
	}

	c := Content{Meta: e.Meta}
	var dst []byte
	if owned {
		dst = make([]byte, e.Size)
	} else {
		c.buf = getBuf(int(e.Size))
		dst = *c.buf
	}
	if c.Data, err = s2.Decode(dst, payload); err != nil {
		c.Release()
		return Content{}, fmt.Errorf("%w: %w", errCorrupt, err)
	}
	return c, nil
}

// removeFile unlinks a paste. With durable set, the directory is synced so the
// removal survives a crash (used for burns and explicit deletes).
func (s *Store) removeFile(key string, durable bool) error {
	p := s.path(key)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if durable {
		if d, err := os.Open(filepath.Dir(p)); err == nil {
			_ = d.Sync() // best effort: unsupported on some platforms
			_ = d.Close()
		}
	}
	return nil
}

// load rebuilds the index from file headers. It runs once, before the reaper
// starts. Unreadable files are reported and left in place for inspection.
func (s *Store) load() error {
	prefixes, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	now := time.Now()
	var found []*entry
	for _, p := range prefixes {
		if !p.IsDir() || len(p.Name()) != 2 {
			continue
		}
		dir := filepath.Join(s.dir, p.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			full := filepath.Join(dir, f.Name())
			if strings.HasPrefix(f.Name(), tmpPrefix) {
				_ = os.Remove(full) // interrupted write
				continue
			}
			key, ok := strings.CutSuffix(f.Name(), fileExt)
			if !ok || !f.Type().IsRegular() || !ValidKey(key) || key[:2] != p.Name() {
				continue
			}
			e, err := readEntry(full, key)
			if err != nil {
				s.log.Warn("skipping unreadable paste", "file", full, "err", err)
				continue
			}
			if !now.Before(e.ExpiresAt) {
				_ = os.Remove(full)
				continue
			}
			found = append(found, e)
		}
	}
	// Oldest expiry first, so the longest-lived copy ends up as the
	// deduplication target.
	slices.SortFunc(found, func(a, b *entry) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	for _, e := range found {
		s.insert(e)
	}
	return nil
}

func readEntry(path, key string) (*entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var h [headerSize]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return nil, errCorrupt
	}
	e, err := decodeHeader(h[:], key)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	e.diskSize = info.Size()
	return e, nil
}
