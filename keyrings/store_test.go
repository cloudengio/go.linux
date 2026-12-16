// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"cloudeng.io/linux/keyrings"
	"github.com/cloudengio/keyctl"
)

// testKeyring returns a keyring of the test's own, so that one test's keys
// are neither seen nor removed by another's.
//
// It is created under the session keyring, and given KEY_POS_ALL and
// KEY_USR_ALL so that it can be used by a thread that does not possess it.
// Both choices are about the conformance suite's concurrent sub-tests, whose
// goroutines run on OS threads the test did not create: the session keyring
// is the only one of the process's keyrings that predates every one of those
// threads and so is in all of their subscriptions, and the owner permissions
// cover the threads whose subscription the other tests in this package have
// since replaced with KEYCTL_JOIN_SESSION_KEYRING. The per-UID user keyring
// is no use as the parent: it is not possessed at all, and in a container a
// keyring created under it cannot even be added to.
//
// The keys the Store writes are covered by DefaultKeyPermissions, which is
// there for the same reason.
func testKeyring(t *testing.T, name string, opts ...keyrings.Option) (*keyrings.T, keyctl.Keyring) {
	t.Helper()
	parent, err := keyctl.SessionKeyring()
	if err != nil {
		t.Fatalf("SessionKeyring failed: %v", err)
	}
	ring, err := keyctl.CreateKeyring(parent, fmt.Sprintf("%s-%d", name, time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateKeyring failed: %v", err)
	}
	if err := keyctl.SetPerm(ring, keyctl.PermProcessAll|keyctl.PermUserAll); err != nil {
		t.Fatalf("SetPerm failed: %v", err)
	}
	t.Cleanup(func() {
		_ = keyctl.Unlink(parent, ring)
	})

	kr, err := keyrings.New(append([]keyrings.Option{keyrings.WithKeyring(ring)}, opts...)...)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	return kr, ring
}

func newStore(t *testing.T, kr *keyrings.T, prefix string, opts ...keyrings.StoreOption) *keyrings.Store {
	t.Helper()
	s, err := keyrings.NewStore(kr, prefix, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestKeyringsStore(t *testing.T) {
	kr, _ := testKeyring(t, "go-linux-store-test")

	var seq atomic.Int64
	lockDir := t.TempDir()
	stores := func(t *testing.T) objstore.Store {
		t.Helper()
		prefix := fmt.Sprintf("objstore-%d", seq.Add(1))
		return newStore(t, kr, prefix, keyrings.WithStoreLockDir(lockDir))
	}

	// The Scope claimed must follow the lock that provides it: file locks
	// exclude every process sharing the lock directory, an in-process lock
	// only this one.
	if got, want := newStore(t, kr, "p", keyrings.WithStoreLockDir(lockDir)).Scope(), objstore.ScopeHost; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}
	if got, want := newStore(t, kr, "p", keyrings.WithStoreLockDir("")).Scope(), objstore.ScopeProcess; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}
	locker, err := objstore.NewFileLocker(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := newStore(t, kr, "p",
		keyrings.WithStoreLocker(locker, objstore.ScopeGlobal)).Scope(), objstore.ScopeGlobal; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}

	objstoretest.Run(t, stores)
}

// Two Stores over one keyring and one lock directory must exclude each other,
// which is what the Scope they report claims. They stand in for two
// processes: nothing is shared but the keys and the lock files, as a separate
// lock directory per Store would demonstrate nothing.
func TestKeyringsStoreScope(t *testing.T) {
	kr, _ := testKeyring(t, "go-linux-scope-test")
	var seq atomic.Int64
	lockDir := t.TempDir()
	objstoretest.RunScope(t, func(t *testing.T) (objstore.Store, objstore.Store) {
		prefix := fmt.Sprintf("objstore-scope-%d", seq.Add(1))
		opts := []keyrings.StoreOption{keyrings.WithStoreLockDir(lockDir)}
		return newStore(t, kr, prefix, opts...), newStore(t, kr, prefix, opts...)
	})
}

// An operation that is waiting for a key's lock must honour its context,
// which is what objstore.Store requires of every method and what the keyring
// syscalls, having no context of their own, cannot provide.
func TestKeyringsStoreContextWhilstLocked(t *testing.T) {
	kr, _ := testKeyring(t, "go-linux-ctx-test")
	lockDir := t.TempDir()
	first := newStore(t, kr, "ctx", keyrings.WithStoreLockDir(lockDir))

	// A Locker of its own over the same directory holds the lock for "key",
	// which is what another process holding it looks like to the Store: it is
	// the lock files, not this process's memory, that the Store then waits
	// on. Keys are striped, so the name is the Store's own, unprefixed key.
	locker, err := objstore.NewFileLocker(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := locker.Lock(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unlock(context.WithoutCancel(t.Context())) }()

	ctx, cancel := context.WithCancel(t.Context())
	waiting := make(chan error, 1)
	go func() {
		_, _, err := first.Get(ctx, "key")
		waiting <- err
	}()
	select {
	case err := <-waiting:
		t.Fatalf("Get did not wait for the lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Get whilst waiting for a canceled context: got %v, want %v", err, context.Canceled)
		}
	case <-time.After(time.Minute):
		t.Error("Get ignored the cancellation of its context")
	}
}
