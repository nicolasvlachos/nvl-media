package storage

import (
	"context"
	"errors"
	"github.com/nicolasvlachos/nvl-media/media"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalExclusivityAndTraversal(t *testing.T) {
	s, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err = s.Put(ctx, "../escape.txt", strings.NewReader("hi"), 2, "text/plain"); err == nil {
		t.Fatal("traversal accepted")
	}
	if err = s.Put(ctx, "nested/file.txt", strings.NewReader("hi"), 2, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if err = s.Put(ctx, "nested/file.txt", strings.NewReader("no"), 2, "text/plain"); err == nil {
		t.Fatal("overwriting allowed")
	}
	r, err := s.Open(ctx, "nested/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(b) != "hi" {
		t.Fatalf("wrong bytes: %q %v", b, err)
	}
}

func TestLocalMissingAndNilReader(t *testing.T) {
	s, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err = s.Open(ctx, "missing/file.txt"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("missing error %v", err)
	}
	if err = s.Put(ctx, "test.txt", nil, 2, "text/plain"); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("nil reader %v", err)
	}
	if err = s.Put(ctx, "test.txt", strings.NewReader("too long"), 2, "text/plain"); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("size mismatch %v", err)
	}
	if _, err = s.Open(ctx, "test.txt"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("partial key remained: %v", err)
	}
	if err = s.Delete(ctx, "missing"); err != nil {
		t.Fatal(err)
	}
}

func TestLocalDisksIsolation(t *testing.T) {
	base := t.TempDir()
	_, err := OpenLocalDisks(map[string]LocalDiskConfig{"public": {Directory: base, Visibility: media.Public}, "private": {Directory: filepath.Join(base, "nested"), Visibility: media.Private}})
	if !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("overlap accepted %v", err)
	}
	d, err := OpenLocalDisks(map[string]LocalDiskConfig{"public": {Directory: filepath.Join(base, "public"), Visibility: media.Public, AllowAnonymousRead: true}, "private": {Directory: filepath.Join(base, "private"), Visibility: media.Private}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if !d.Disks["public"].AllowAnonymousRead || d.Disks["public"].AllowPrivate || !d.Disks["private"].PhysicallyPrivate || d.Disks["private"].AllowAnonymousRead {
		t.Fatal("incorrect disk policies")
	}
}

func TestLocalRootSymlinkAndCancellation(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "existing.txt"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s, err := NewLocal(base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err = s.Open(ctx, "link/existing.txt"); err == nil {
		t.Fatal("symlink escape read")
	}
	if err = s.Put(ctx, "link/new.txt", strings.NewReader("x"), 1, "text/plain"); err == nil {
		t.Fatal("symlink escape put")
	}
	if err = s.Delete(ctx, "link/existing.txt"); err == nil {
		t.Fatal("symlink escape delete")
	}
	bytes, err := os.ReadFile(filepath.Join(outside, "existing.txt"))
	if err != nil || string(bytes) != "untouched" {
		t.Fatalf("outside file changed: %q %v", bytes, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = s.Put(canceled, "canceled.txt", strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel put: %v", err)
	}
	if _, err = s.Open(canceled, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel open: %v", err)
	}
	if err = s.Delete(canceled, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel delete: %v", err)
	}
	if err = s.Check(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel check: %v", err)
	}
	if _, err = s.Open(ctx, "."); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("root opened: %v", err)
	}
	if err = os.Mkdir(filepath.Join(base, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Open(ctx, "directory"); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("directory opened: %v", err)
	}
}
