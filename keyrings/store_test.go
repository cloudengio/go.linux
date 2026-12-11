// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings_test

import (
	"fmt"
	"sync/atomic"
	"testing"

	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"cloudeng.io/linux/keyrings"
)

func TestKeyringsStore(t *testing.T) {
	joinSessionKeyring(t)
	kr, err := keyrings.New()
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	var seq atomic.Int64
	lockDir := t.TempDir()
	newStore := func(t *testing.T) objstore.Store {
		t.Helper()
		prefix := fmt.Sprintf("objstore-%d", seq.Add(1))
		return keyrings.NewStore(kr, prefix, keyrings.WithStoreLockDir(lockDir))
	}

	if got, want := keyrings.NewStore(kr, "p", keyrings.WithStoreLockDir(lockDir)).Scope(), objstore.ScopeHost; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}
	if got, want := keyrings.NewStore(kr, "p", keyrings.WithStoreLockDir("")).Scope(), objstore.ScopeProcess; got != want {
		t.Fatalf("Scope() = %v, want %v", got, want)
	}

	objstoretest.Run(t, newStore)
}
