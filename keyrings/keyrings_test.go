// Copyright 2025 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

//go:build linux

package keyrings_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"cloudeng.io/file"
	"cloudeng.io/linux/keyrings"
)

func init() {
	var rf file.ReadFileFS
	var wf file.WriteFileFS
	rf, _ = keyrings.New()
	wf, _ = keyrings.New()
	_, _ = rf, wf
}

func TestKeyrings(t *testing.T) {
	ctx := context.Background()
	kr, _ := testKeyring(t, "go-linux-keyrings-test")

	name := fmt.Sprintf("test-key-%d", time.Now().UnixNano())
	data := []byte("secret-data")

	// Test Write
	if err := kr.WriteFileCtx(ctx, name, data, 0); err != nil {
		t.Fatalf("WriteFileCtx %v failed: %v", name, err)
	}

	// Test Read
	got, err := kr.ReadFileCtx(ctx, name)
	if err != nil {
		t.Fatalf("ReadFileCtx failed: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("ReadFileCtx got %q, want %q", got, data)
	}

	// Test Delete
	if err := kr.Delete(ctx, name); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Test Not Exist
	_, err = kr.ReadFileCtx(ctx, name)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadFileCtx expected error for deleted key, got %v", err)
	}
}

func runKeyctl(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "keyctl", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("runKeyctl: %v failed: %s: %v", strings.Join(cmd.Args, " "), out, err)
	}
	return string(bytes.TrimSpace(out))
}

// The keyring is named to keyctl(1) by its serial number rather than as "@s":
// the test has a keyring of its own, and a child process inherits the session
// keyring that this one is linked to and so possesses it either way. Joining
// a new session keyring instead, as this test used to, replaces it for the
// calling OS thread alone, which leaves the Go runtime free to schedule
// later goroutines on a thread that no longer possesses what the test wrote.
func TestKeyctlInterop(t *testing.T) {
	ctx := t.Context()
	kr, ring := testKeyring(t, "go-linux-interop-test")
	ringID := strconv.FormatInt(int64(ring.Id()), 10)

	then := time.Now().UnixNano()
	name := fmt.Sprintf("test-key-%d", then)
	data := "secret-data"

	// Test Write
	out := runKeyctl(t, "add", "user", name, data, ringID)
	defer func(key string) {
		runKeyctl(t, "unlink", key, ringID)
	}(out)

	got, err := kr.ReadFileCtx(ctx, name)
	if err != nil {
		t.Fatalf("ReadFileCtx failed: %v", err)
	}
	if string(got) != data {
		t.Errorf("ReadFileCtx got %q, want %q", got, data)
	}

	then++
	name = fmt.Sprintf("test-key-%d", then)
	data = "secret-data"

	if err := kr.WriteFileCtx(ctx, name, []byte(data), 0); err != nil {
		t.Fatalf("WriteFileCtx %v failed: %v", name, err)
	}

	out = runKeyctl(t, "search", ringID, "user", name)
	defer func() {
		if err := kr.Delete(ctx, name); err != nil {
			t.Logf("Delete failed: %v", err)
		}
	}()

	out = runKeyctl(t, "print", out)
	if out != data {
		t.Errorf("runKeyctl: print got %q, want %q", out, data)
	}

}
