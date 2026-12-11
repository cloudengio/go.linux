// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strings"

	"cloudeng.io/file/objstore"
	"cloudeng.io/sync/ctxsync"
)

var (
	_ objstore.Store  = (*Store)(nil)
	_ objstore.Lister = (*Store)(nil)
)

const storePayloadVersion = byte(1)

// StoreOption configures a Store.
type StoreOption func(*storeOptions)

type storeOptions struct {
	lockDir   string
	lockerSet bool
	locker    objstore.Locker
	scope     objstore.Scope
}

// WithStoreLockDir sets the directory used for the advisory lock files that
// make a Store's read-modify-write sequences atomic across processes, see
// objstore.NewFileLocker. The default is a directory under os.TempDir.
//
// The directory must be visible to every process sharing the keyring, which
// for the intended use of this package — a keyring passed into a container —
// means that the processes inside the container that share the keyring must
// also share the mount this directory is on. An empty string selects an
// in-process lock instead, and so a Store whose Scope is
// objstore.ScopeProcess rather than objstore.ScopeHost: two processes will
// then interleave a read-modify-write and lose writes.
func WithStoreLockDir(dir string) StoreOption {
	return func(o *storeOptions) {
		o.lockDir = dir
		o.lockerSet = false
		o.locker = nil
	}
}

// WithStoreLocker sets the Locker used to serialize operations on a key, and
// the Scope that the Store reports as a result; it is the caller's
// responsibility that the two agree. It is intended for a lock whose scope
// differs from that of the lock files, such as the objstore.NewLeaseLocker
// over a shared Store that objstore.ScopeGlobal requires. A nil Locker leaves
// the default, or whatever WithStoreLockDir selected, in place.
func WithStoreLocker(l objstore.Locker, scope objstore.Scope) StoreOption {
	return func(o *storeOptions) {
		if l == nil {
			return
		}
		o.locker = l
		o.lockerSet = true
		o.scope = scope
	}
}

func newStoreOptions(opts []StoreOption) storeOptions {
	o := storeOptions{
		lockDir: filepath.Join(os.TempDir(), "cloudeng-keyrings-locks"),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// resolve returns the Locker and Scope that o selects.
func (o storeOptions) resolve() (objstore.Locker, objstore.Scope, error) {
	switch {
	case o.lockerSet:
		return o.locker, o.scope, nil
	case o.lockDir == "":
		return keyedLocker{ctxsync.NewKeyedMutex(ctxsync.DefaultStripes)}, objstore.ScopeProcess, nil
	}
	l, err := objstore.NewFileLocker(o.lockDir)
	if err != nil {
		return nil, 0, err
	}
	return l, objstore.ScopeHost, nil
}

// keyedLocker is the in-process Locker used when no lock directory is
// configured. It provides the same exclusion that objstore.NewFileLocker does
// within one process and none beyond it.
type keyedLocker struct {
	locks *ctxsync.KeyedMutex
}

// Lock implements objstore.Locker.
func (l keyedLocker) Lock(ctx context.Context, key string) (func(context.Context) error, error) {
	unlock, err := l.locks.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	return func(context.Context) error {
		unlock()
		return nil
	}, nil
}

// Store is an objstore.Store and objstore.Lister backed by Linux kernel
// keyrings. Each object is one "user" key in the keyring, described as
// "<prefix>/<key>" or as "<key>" if prefix is empty.
//
// A keyring has no conditional write, so the atomicity that objstore.Store
// requires comes from an objstore.Locker held for the whole of each
// operation: by default the advisory file locks of objstore.NewFileLocker,
// which make the guarantees hold across every process that uses the same lock
// directory (see WithStoreLockDir and WithStoreLocker). They do not extend to
// a process that writes the same keyring without taking the lock, including
// keyctl(1).
//
// Versions are derived from an object's contents, see objstore.ContentVersion.
//
// The keyring must be one that every goroutine agrees on, which rules out the
// special keyrings for a program that joins a new session keyring: see T.
// Nothing here can detect the disagreement, because the kernel reports a
// search of the wrong keyring exactly as it reports a key that is not there,
// so the Store would report ErrNotExist for a key it had just written.
//
// Keyrings are small: the kernel bounds both the number of keys a user may
// hold and the bytes of payload across them (/proc/sys/kernel/keys/maxkeys
// and maxbytes, 200 and 20000 by default for a non-root user), and a quota
// exceeded whilst writing is reported by Put as EDQUOT. This Store is for the
// handful of secrets a container is started with, not for bulk storage.
type Store struct {
	kr     *T
	prefix string
	locker objstore.Locker
	scope  objstore.Scope
}

// NewStore returns a Store backed by kr. If prefix is non-empty, keys are
// stored with "<prefix>/" prepended to the key description, which is how two
// Stores over one keyring keep separate namespaces. An error is returned if
// the lock directory cannot be created.
func NewStore(kr *T, prefix string, opts ...StoreOption) (*Store, error) {
	locker, scope, err := newStoreOptions(opts).resolve()
	if err != nil {
		return nil, err
	}
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	return &Store{
		kr:     kr,
		prefix: p,
		locker: locker,
		scope:  scope,
	}, nil
}

func (s *Store) keyName(key string) string {
	return s.prefix + key
}

// lock validates key, then waits for its lock, and returns the function to
// release it. The lock is released with a context of its own so that it is
// released even when ctx is done by the time the operation completes.
func (s *Store) lock(ctx context.Context, key string) (func(), error) {
	if err := objstore.ValidateKey(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := s.locker.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	release := context.WithoutCancel(ctx)
	return func() { _ = unlock(release) }, nil
}

// Scope implements objstore.Store.
func (s *Store) Scope() objstore.Scope {
	return s.scope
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
	unlock, err := s.lock(ctx, key)
	if err != nil {
		return nil, "", err
	}
	defer unlock()

	data, ver, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if !exists {
		return nil, "", objstore.NotExistError(key)
	}
	return data, ver, nil
}

// Put implements objstore.Store. PutOptions.Perm is ignored: access to a key
// is governed by the keyring's own permissions, see keyctl_setperm(3).
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (objstore.Version, error) {
	unlock, err := s.lock(ctx, key)
	if err != nil {
		return "", err
	}
	defer unlock()

	_, curVer, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return "", err
	}
	if err := opts.Check(exists, curVer); err != nil {
		return "", err
	}
	if err := s.kr.WriteFileCtx(ctx, s.keyName(key), encodeStorePayload(data), opts.Perm); err != nil {
		return "", err
	}
	return objstore.ContentVersion(data), nil
}

// Delete implements objstore.Store.
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) error {
	unlock, err := s.lock(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()

	_, curVer, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return err
	}
	if !exists {
		return objstore.NotExistError(key)
	}
	if ifMatch != "" && curVer != ifMatch {
		return objstore.ConflictError(key, "version mismatch")
	}
	return s.deleteLocked(ctx, key)
}

func (s *Store) deleteLocked(ctx context.Context, key string) error {
	err := s.kr.Delete(ctx, s.keyName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return objstore.NotExistError(key)
	}
	return err
}

// Take implements objstore.Store.
func (s *Store) Take(ctx context.Context, key string) ([]byte, error) {
	unlock, err := s.lock(ctx, key)
	if err != nil {
		return nil, err
	}
	defer unlock()

	data, _, exists, err := s.getLocked(ctx, key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, objstore.NotExistError(key)
	}
	if err := s.deleteLocked(ctx, key); err != nil {
		return nil, err
	}
	return data, nil
}

// List implements objstore.Lister. Only the keys of this Store's own keyring
// are listed, and only those that it could have written: a "user" key whose
// description starts with the Store's prefix. A key that the caller may not
// view is skipped rather than reported, since it cannot be read either.
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		if err := ctx.Err(); err != nil {
			yield("", err)
			return
		}
		names, err := s.kr.list()
		if err != nil {
			yield("", err)
			return
		}
		fullPrefix := s.prefix + prefix
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				yield("", err)
				return
			}
			if !strings.HasPrefix(name, fullPrefix) {
				continue
			}
			if !yield(strings.TrimPrefix(name, s.prefix), nil) {
				return
			}
		}
	}
}
