// Copyright 2025 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

// Package keyrings provides a file based API for working with
// the linux kernel keyrings facility. It is primarily intended
// for injecting and accssing secrets inside a linux docker
// container without having to use docker swarm or other
// container orchestration tools.
// A typical use case would be to pipe in cloud service
// credentials to a container when it is started and for those
// credentials to be used to access other services, such as
// a cloud secrets manager etc. It is not intended for
// user centric, interactive use, as per the gnome or macos
// keychain/keyring facilities.
package keyrings

import (
	"context"
	"io/fs"
	"syscall"

	"github.com/cloudengio/keyctl"
)

// keyringType is the type that keyctl reports for a nested keyring, as
// opposed to a key holding a secret.
const keyringType = "keyring"

// Option represents an option for configuring a keyrings.T
type Option func(o *options)

// WithKeyring specifies the keyring to use for storing and retrieving
// secrets.
//
// Prefer a keyring with an identifier of its own, such as one from
// keyctl.CreateKeyring or keyctl.OpenKeyring, over the special keyrings that
// keyctl.SessionKeyring and its siblings return: see T for why that matters
// to a program with more than one goroutine.
func WithKeyring(keyring keyctl.Keyring) Option {
	return func(o *options) {
		o.keyring = keyring
	}
}

// WithKeyPermissions sets the permissions applied to each key written. The
// default is to leave the permissions that the kernel applies when a key is
// created, which are all permissions for a caller that possesses the key and
// view for its owner.
//
// Granting the owner more, with keyctl.PermUserAll, is what allows a caller
// that does not possess a key to use it, possession being a property of a
// thread's keyring subscription rather than of the uid it runs as. It is
// worth doing only for a keyring that is reached by its identifier rather
// than through the subscription a process inherited, since it also means that
// any process running as the same user may read the key once it can reach the
// keyring; note that the permissions cannot be set at all by a caller that
// does not already possess the key.
func WithKeyPermissions(perm keyctl.KeyPerm) Option {
	return func(o *options) {
		o.perm = perm
	}
}

type options struct {
	keyring keyctl.Keyring
	perm    keyctl.KeyPerm
}

// T provides access to linux kernel keyrings.
//
// A T over one of the special keyrings — what keyctl.SessionKeyring,
// keyctl.UserKeyring, keyctl.ProcessKeyring and keyctl.ThreadKeyring return,
// and so what New uses by default — names its keyring by a negative constant
// that the kernel resolves against the *calling thread* on every call, rather
// than by the keyring's own identifier. Two goroutines therefore agree on
// which keyring that is only for as long as their OS threads do, and a
// program that calls KEYCTL_JOIN_SESSION_KEYRING, which replaces the session
// keyring of the one thread that calls it, breaks that agreement for every
// thread cloned before the call: a secret written by one goroutine is then
// simply absent for another, reported as fs.ErrNotExist rather than as an
// error, since a search that finds nothing and a search of the wrong keyring
// are indistinguishable.
//
// Pass WithKeyring a keyring with an identifier of its own to avoid this
// entirely; keyctl.CreateKeyring and keyctl.OpenKeyring return one.
type T struct {
	opts options
}

// New creates a new keyrings.T. If WithKeyring is not specified then the
// session keyring is used, which is the keyring that secrets piped into a
// container are injected into, and which carries the caveat described for T.
func New(opts ...Option) (*T, error) {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}
	kr := &T{opts: o}
	if o.keyring == nil {
		skr, err := keyctl.SessionKeyring()
		if err != nil {
			return nil, err
		}
		kr.opts.keyring = skr
	}
	return kr, nil
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	errno, ok := err.(syscall.Errno)
	if !ok {
		return err
	}
	if errno == syscall.ENOKEY {
		return fs.ErrNotExist
	}
	return err
}

func (s *T) get(name string) (*keyctl.Key, error) {
	key, err := s.opts.keyring.Search(name)
	return key, mapError(err)
}

// ReadFileCtx reads a secret from the kernel keyring.
func (s *T) ReadFileCtx(_ context.Context, name string) ([]byte, error) {
	key, err := s.get(name)
	if err != nil {
		return nil, err
	}
	return key.Get()
}

func (s *T) ReadFile(name string) ([]byte, error) {
	return s.ReadFileCtx(context.Background(), name)
}

// WriteFileCtx writes a secret to the kernel keyring. The fs.FileMode
// parameter is ignored: a key's access is governed by its own permissions,
// see WithKeyPermissions.
func (s *T) WriteFileCtx(_ context.Context, name string, data []byte, _ fs.FileMode) error {
	key, err := s.opts.keyring.Add(name, data)
	if err != nil {
		return mapError(err)
	}
	if s.opts.perm == 0 {
		return nil
	}
	if err := keyctl.SetPerm(key, s.opts.perm); err != nil {
		// The key exists but is not protected as asked for, and SetPerm is
		// the call most likely to be refused here, since it requires
		// possession of the key: see T. Returning the error whilst leaving a
		// key behind with the kernel's default permissions would be both a
		// write the caller is told did not happen and a secret stored more
		// permissively than it asked for, so the key is removed first. The
		// unlink is not reported on: the error to answer with is the one that
		// says why the write did not stand.
		_ = keyctl.Unlink(s.opts.keyring, key)
		return mapError(err)
	}
	return nil
}

func (s *T) WriteFile(name string, data []byte, mode fs.FileMode) error {
	return s.WriteFileCtx(context.Background(), name, data, mode)
}

// list returns the descriptions of the keys linked directly to the keyring,
// excluding any nested keyring, since this package stores a secret as a key
// and never as a keyring. A key that cannot be described is skipped: it
// cannot be read either, and so is none of this package's.
func (s *T) list() ([]string, error) {
	refs, err := keyctl.ListKeyring(s.opts.keyring)
	if err != nil {
		return nil, mapError(err)
	}
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		info, err := ref.Info()
		if err != nil {
			continue
		}
		if info.Type == keyringType {
			continue
		}
		names = append(names, info.Name)
	}
	return names, nil
}

// Delete removes a secret from the kernel keyring.
func (s *T) Delete(_ context.Context, name string) error {
	key, err := s.get(name)
	if err != nil {
		return err
	}
	return key.Unlink()
}
