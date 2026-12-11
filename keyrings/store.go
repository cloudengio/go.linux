// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"cloudeng.io/file/objstore"
	"cloudeng.io/os/lockedfile"
)

var _ objstore.Store = (*Store)(nil)

const (
	storePayloadVersion = byte(1)
	numLockStripes      = 64
)

// StoreOption configures a Store.
type StoreOption func(*storeOptions)

type storeOptions struct {
	lockDir string
}

// WithStoreLockDir sets the directory used for cross-process advisory lock
// files. An empty string disables file locking and causes Store.Scope to
// report objstore.ScopeProcess instead of objstore.ScopeHost.
func WithStoreLockDir(dir string) StoreOption {
	return func(o *storeOptions) {
		o.lockDir = dir
	}
}

// Store is an objstore.Store backed by Linux kernel keyrings. Each key is
// stored as one keyring entry under "<prefix>/<key>" (or "<key>" if prefix is
// empty). Store serializes operations per key using in-process mutex stripes
// and, when a lock directory is configured (the default), advisory file locks
// via lockedfile, reporting objstore.ScopeHost.
type Store struct {
	kr      *T
	prefix  string
	lockDir string
	stripes [numLockStripes]sync.Mutex
}

// NewStore creates a new Store backed by kr. If prefix is non-empty, keys are
// stored with "<prefix>/" prepended to the key description. By default, Store
// uses a lock directory under os.TempDir() for cross-process synchronization.
func NewStore(kr *T, prefix string, opts ...StoreOption) *Store {
	o := storeOptions{
		lockDir: filepath.Join(os.TempDir(), "cloudeng-keyrings-locks"),
	}
	for _, opt := range opts {
		opt(&o)
	}
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	return &Store{
		kr:      kr,
		prefix:  p,
		lockDir: o.lockDir,
	}
}

func (s *Store) keyName(key string) string {
	return s.prefix + key
}

func (s *Store) lock(key string) (func(), error) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	stripe := int(h.Sum32() % numLockStripes)
	s.stripes[stripe].Lock()

	if s.lockDir == "" {
		return s.stripes[stripe].Unlock, nil
	}
	if err := os.MkdirAll(s.lockDir, 0700); err != nil {
		s.stripes[stripe].Unlock()
		return nil, err
	}
	lf := lockedfile.MutexAt(filepath.Join(s.lockDir, fmt.Sprintf("%02x.lock", stripe)))
	unlockFile, err := lf.Lock()
	if err != nil {
		s.stripes[stripe].Unlock()
		return nil, err
	}
	return func() {
		unlockFile()
		s.stripes[stripe].Unlock()
	}, nil
}

// Scope implements objstore.Store.
func (s *Store) Scope() objstore.Scope {
	if s.lockDir != "" {
		return objstore.ScopeHost
	}
	return objstore.ScopeProcess
}

func encodeStorePayload(data []byte) []byte {
	out := make([]byte, 1+len(data))
	out[0] = storePayloadVersion
	copy(out[1:], data)
	return out
}

func decodeStorePayload(raw []byte) ([]byte, error) {
	if len(raw) == 0 || raw[0] != storePayloadVersion {
		return nil, fmt.Errorf("keyrings store: invalid payload header")
	}
	out := make([]byte, len(raw)-1)
	copy(out, raw[1:])
	return out, nil
}

func (s *Store) getLocked(ctx context.Context, key string) ([]byte, objstore.Version, bool, error) {
	raw, err := s.kr.ReadFileCtx(ctx, s.keyName(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	data, err := decodeStorePayload(raw)
	if err != nil {
		return nil, "", false, err
	}
	return data, objstore.ContentVersion(data), true, nil
}

// Get implements objstore.Store.
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	unlock, err := s.lock(key)
	if err != nil {
		return nil, "", err
	}
	defer unlock()

	data, ver, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if !exists {
		return nil, "", objstore.ErrNotExist
	}
	return data, ver, nil
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (objstore.Version, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return "", err
	}
	if opts.IfMatch != "" && opts.IfAbsent {
		return "", fmt.Errorf("%w: IfMatch and IfAbsent cannot both be set", objstore.ErrInvalidOptions)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	unlock, err := s.lock(key)
	if err != nil {
		return "", err
	}
	defer unlock()

	_, curVer, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return "", err
	}
	if opts.IfAbsent && exists {
		return "", objstore.ErrConflict
	}
	if opts.IfMatch != "" && (!exists || curVer != opts.IfMatch) {
		return "", objstore.ErrConflict
	}

	if err := s.kr.WriteFileCtx(ctx, s.keyName(key), encodeStorePayload(data), opts.Perm); err != nil {
		return "", err
	}
	return objstore.ContentVersion(data), nil
}

// Delete implements objstore.Store.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) error {
	if err := objstore.ValidateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	unlock, err := s.lock(key)
	if err != nil {
		return err
	}
	defer unlock()

	_, curVer, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return err
	}
	if !exists {
		return objstore.ErrNotExist
	}
	if ifMatch != "" && curVer != ifMatch {
		return objstore.ErrConflict
	}
	err = s.kr.Delete(ctx, s.keyName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return objstore.ErrNotExist
	}
	return err
}

// Take implements objstore.Store.
func (s *Store) Take(ctx context.Context, key string) ([]byte, error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := s.lock(key)
	if err != nil {
		return nil, err
	}
	defer unlock()

	data, _, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, objstore.ErrNotExist
	}
	if err := s.kr.Delete(ctx, s.keyName(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return data, nil
}
