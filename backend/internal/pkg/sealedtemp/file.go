// Package sealedtemp provides bounded, anonymous scratch files. The key never
// leaves the process and each file has a single writer followed by a reader.
package sealedtemp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"io"
	"os"
)

const blockSize = 64 << 10

type File struct {
	lease       lease
	writer      cursor
	aead        cipher.AEAD
	limit, size int64
	buf         []byte
	nonce       [12]byte
	finished    bool
	failed      error
}

// New reserves the worst-case payload size before opening a file. Unlink
// before the first write so a crash cannot leave a named artifact behind.
func New(limit int64) (*File, error) { return shared.open(limit) }

func (p *pool) open(limit int64) (_ *File, err error) {
	defer func() {
		if err != nil {
			p.fallback()
		}
	}()
	if limit <= 0 || limit > 2*maxCapacity {
		return nil, errCapacity
	}
	s := &File{limit: limit}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key[:])
	clear(key[:])
	if err == nil {
		s.aead, err = cipher.NewGCM(block)
	}
	if err != nil {
		return nil, err
	}
	size := limit + (1+(limit-1)/blockSize)*int64(s.aead.Overhead())
	s.lease, err = p.acquire((size + 4095) &^ 4095)
	if err != nil {
		return nil, err
	}
	s.buf = make([]byte, 0, blockSize+s.aead.Overhead())
	return s, nil
}

func (s *File) Write(p []byte) (int, error) {
	if s.failed != nil {
		return 0, s.failed
	}
	if s.finished || s.lease.pool == nil {
		return 0, os.ErrClosed
	}
	if int64(len(p)) > s.limit-s.size {
		return 0, errCapacity
	}
	n := len(p)
	for len(p) > 0 {
		k := min(len(p), blockSize-len(s.buf))
		s.buf = append(s.buf, p[:k]...)
		s.size += int64(k)
		p = p[k:]
		if len(s.buf) == blockSize {
			if err := s.flush(); err != nil {
				return n - len(p), err
			}
		}
	}
	return n, nil
}

func (s *File) flush() error {
	if len(s.buf) == 0 || s.failed != nil {
		return s.failed
	}
	// A fresh key per file makes the monotonically increasing block index unique.
	binary.BigEndian.PutUint64(s.nonce[4:], uint64((s.size-1)/blockSize))
	sealed := s.aead.Seal(s.buf[:0], s.nonce[:], s.buf, nil)
	s.failed = s.writer.transfer(&s.lease, sealed, true)
	if s.failed != nil {
		s.lease.pool.fallback()
	}
	s.buf = s.buf[:0]
	return s.failed
}

func (s *File) Finish() error {
	if s.lease.pool == nil {
		return os.ErrClosed
	}
	s.finished = true
	err := s.flush()
	// Staged audit bodies usually live for the rest of a long stream
	// without a read. Do not pin a scratch block for each open file.
	clear(s.buf[:cap(s.buf)])
	s.buf = nil
	return err
}

func (s *File) Bytes() ([]byte, error) {
	scratch := s.buf
	if err := s.Finish(); err != nil {
		return nil, err
	}
	if scratch == nil && s.size > 0 {
		scratch = make([]byte, min(blockSize, int(s.size))+s.aead.Overhead())
	}
	dst := make([]byte, int(s.size))
	var reader cursor
	for pos := 0; pos < len(dst); pos += blockSize {
		n := min(blockSize, len(dst)-pos)
		frame := scratch[:n+s.aead.Overhead()]
		if err := reader.transfer(&s.lease, frame, false); err != nil {
			return nil, err
		}
		binary.BigEndian.PutUint64(s.nonce[4:], uint64(pos/blockSize))
		part, err := s.aead.Open(dst[pos:pos], s.nonce[:], frame, nil)
		if err != nil {
			return nil, err
		}
		if len(part) != n {
			return nil, io.ErrUnexpectedEOF
		}
	}
	return dst, nil
}

func (s *File) Close() error {
	if s == nil || s.lease.pool == nil {
		return nil
	}
	err := s.lease.close()
	clear(s.buf[:cap(s.buf)])
	s.lease, s.buf, s.aead = lease{}, nil, nil
	return err
}
