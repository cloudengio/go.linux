// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings_test

import (
	"fmt"
	"testing"
	"time"

	"cloudeng.io/linux/keyrings"
	"github.com/cloudengio/keyctl"
)

// WithKeyPermissions applies the permissions it is given to each key written,
// rather than leaving the kernel's default in place. Verified to fail, by
// reporting the default permissions, when WriteFileCtx does not call SetPerm.
func TestWithKeyPermissions(t *testing.T) {
	parent, err := keyctl.SessionKeyring()
	if err != nil {
		t.Fatalf("SessionKeyring: %v", err)
	}
	ring, err := keyctl.CreateKeyring(parent, fmt.Sprintf("go-linux-perms-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateKeyring: %v", err)
	}
	if err := keyctl.SetPerm(ring, keyctl.PermProcessAll|keyctl.PermUserAll); err != nil {
		t.Fatalf("SetPerm on the keyring: %v", err)
	}
	t.Cleanup(func() { _ = keyctl.Unlink(parent, ring) })

	const want = keyctl.PermProcessAll | keyctl.PermUserAll
	kr, err := keyrings.New(keyrings.WithKeyring(ring), keyrings.WithKeyPermissions(want))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	name := fmt.Sprintf("perm-key-%d", time.Now().UnixNano())
	if err := kr.WriteFileCtx(t.Context(), name, []byte("secret"), 0); err != nil {
		t.Fatalf("WriteFileCtx: %v", err)
	}

	// The key must be there and carry the permissions asked for; a key left
	// behind with the default permissions is the failure this guards against.
	refs, err := keyctl.ListKeyring(ring)
	if err != nil {
		t.Fatalf("ListKeyring: %v", err)
	}
	var found bool
	for _, ref := range refs {
		info, err := ref.Info()
		if err != nil {
			continue
		}
		if info.Name != name {
			continue
		}
		found = true
		if info.Perm != want {
			t.Errorf("key %q has permissions %v, want %v", name, info.Perm, want)
		}
	}
	if !found {
		t.Errorf("key %q was not found in the keyring", name)
	}

	// The data must still be readable through the permissions just set.
	got, err := kr.ReadFileCtx(t.Context(), name)
	if err != nil {
		t.Fatalf("ReadFileCtx: %v", err)
	}
	if string(got) != "secret" {
		t.Errorf("got %q, want %q", got, "secret")
	}
}
