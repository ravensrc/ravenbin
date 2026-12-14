package storage

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/klauspost/compress/s2"
)

// File layout: a fixed 100-byte header followed by one S2 block.
//
//	0  magic "RVN1"     16 expires (unix ns)  64 delete-token SHA-256
//	4  flags            24 raw size           96 CRC-32 of bytes 0..95
//	8  created (unix ns) 32 content SHA-256
const (
	maxPasteSize = 256 << 20
	headerSize   = 100
	magic        = "RVN1"
	flagBurn     = 1
	fileExt      = ".s2"
	tmpPrefix    = ".tmp-"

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
	if e.Size <= 0 || e.Size > maxPasteSize || !e.ExpiresAt.After(e.CreatedAt) || h[4] > flagBurn {
		return nil, errCorrupt
	}
	copy(e.Hash[:], h[32:64])
	copy(e.tokenHash[:], h[64:96])
	return e, nil
}

func (s *Store) writeFile(e *entry, data []byte) (int64, error) {
	bound := s2.MaxEncodedLen(len(data))
	if bound < 0 {
		return 0, errors.New("paste too large to compress")
	}
	buf := getBuf(headerSize + bound)
	defer putBuf(buf)

	encodeHeader(*buf, e)
	compressed := s2.Encode((*buf)[headerSize:], data) //nolint:staticcheck // RVN1 files must remain readable by v1.0.0.
	out := append((*buf)[:headerSize], compressed...)

	size := int64(len(out))
	if used := s.reserved.Add(size); s.maxStorage > 0 && used > s.maxStorage {
		s.reserved.Add(-size)
		return 0, ErrFull
	}
	published := false
	defer func() {
		if !published {
			s.reserved.Add(-size)
		}
	}()
	dest := s.path(e.Key)
	dir := filepath.Dir(dest)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.Mkdir(dir, 0o700)
		if errors.Is(err, fs.ErrExist) {
			info, err = os.Lstat(dir)
		}
	}
	if err != nil {
		return 0, err
	}
	if info != nil && !info.IsDir() {
		return 0, errors.New("invalid storage directory")
	}
	tmp, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return 0, err
	}
	_, err = tmp.Write(out)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	// Windows MoveFile refuses to overwrite, unlike os.Rename. On Unix,
	// linking the finished file gives us the same collision protection.
	if err == nil && runtime.GOOS == "windows" {
		err = syscall.Rename(tmp.Name(), dest)
		if err == nil {
			published = true
			return size, nil
		}
	} else if err == nil {
		err = os.Link(tmp.Name(), dest)
	}
	if cleanupErr := os.Remove(tmp.Name()); cleanupErr != nil {
		s.log.Warn("remove temporary paste", "err", cleanupErr)
	}
	if err != nil {
		return 0, err
	}
	published = true
	return size, nil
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
	if sha256.Sum256(c.Data) != e.Hash {
		c.Release()
		return Content{}, errCorrupt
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
			if f.Type().IsRegular() && strings.HasPrefix(f.Name(), tmpPrefix) {
				if err := os.Remove(full); err != nil {
					s.log.Warn("remove interrupted write", "err", err)
				}
				continue
			}
			key, ok := strings.CutSuffix(f.Name(), fileExt)
			if !ok || !f.Type().IsRegular() || !ValidKey(key) || !strings.EqualFold(key[:2], p.Name()) {
				continue
			}
			if key[:2] != p.Name() {
				// On case-insensitive volumes, multiple prefixes share a directory.
				actual, err := os.Stat(s.path(key))
				original, infoErr := f.Info()
				if err != nil || infoErr != nil || !os.SameFile(original, actual) {
					continue
				}
			}
			e, err := readEntry(full, key)
			if err != nil {
				s.log.Warn("skipping unreadable paste", "file", full, "err", err)
				continue
			}
			if !now.Before(e.ExpiresAt) {
				if err := os.Remove(full); err != nil {
					s.log.Warn("remove expired paste", "err", err)
					s.reserved.Add(e.diskSize)
				}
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
	if e.diskSize <= headerSize || e.diskSize > int64(headerSize+s2.MaxEncodedLen(int(e.Size))) {
		return nil, errCorrupt
	}
	return e, nil
}
