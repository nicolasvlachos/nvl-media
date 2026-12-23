package r2

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Check verifies a run scope. Cleanup deletes only objects with local receipts.
func Check(mode string) error {
	switch mode {
	case "preflight", "pub", "priv", "parts", "verify", "cleanup":
	default:
		return noScope
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	failed := false
	for _, kind := range []string{"pub", "priv", "parts"} {
		if (mode == "pub" || mode == "priv" || mode == "parts") && mode != kind {
			continue
		}
		s, err := newLimited(kind, false)
		if err != nil {
			return noScope
		}
		if err = s.check(ctx, mode); err != nil {
			fmt.Println(kind, mode, safeErr(err))
			failed = true
		}
	}
	if failed {
		return noScope
	}
	return nil
}

func (s *limited) check(ctx context.Context, mode string) error {
	objects, err := s.objects(ctx)
	if err != nil {
		return err
	}
	if mode == "cleanup" {
		for _, k := range objects {
			if err = s.Delete(ctx, k); err != nil {
				fmt.Println(s.kind, "cleanup", safeErr(err))
			}
		}
		objects, err = s.objects(ctx)
		if err != nil {
			return err
		}
	}
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	count := 0
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), "created-") {
			continue
		}
		v, err := os.ReadFile(filepath.Join(s.dir, f.Name()))
		if err != nil {
			return err
		}
		if s.allowed(string(v)) {
			count++
		}
	}
	fmt.Println(s.kind, "confirmed", count, "remaining", len(objects))
	if len(objects) != 0 || (mode == s.kind && count == 0) {
		return noScope
	}
	return nil
}
