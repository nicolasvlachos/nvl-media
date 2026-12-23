package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media"
)

// LocalDiskConfig sets up an independent local storage root. Directory must
// not be inside any other configured disk root; never expose private roots
// through a static server. Public delivery should use the media HTTP handler.
type LocalDiskConfig struct {
	Directory          string
	Prefix             string
	Visibility         media.Visibility
	AllowAnonymousRead bool
}

// LocalDisks owns a set of opened root handles; close it at application shutdown.
type LocalDisks struct {
	Disks  map[string]media.Disk
	stores []*Local
}

func (d *LocalDisks) Close() error {
	var err error
	for _, s := range d.stores {
		err = errors.Join(err, s.Close())
	}
	return err
}

// OpenLocalDisks opens roots, checks overlapping paths including symlink
// aliases, and assembles media.Disk values. It performs filesystem I/O.
func OpenLocalDisks(config map[string]LocalDiskConfig) (*LocalDisks, error) {
	if len(config) == 0 {
		return nil, media.ErrInvalid
	}
	out := &LocalDisks{Disks: map[string]media.Disk{}}
	names := make([]string, 0, len(config))
	for n := range config {
		names = append(names, n)
	}
	sort.Strings(names)
	roots := map[string]string{}
	fail := func(err error) (*LocalDisks, error) { return nil, errors.Join(err, out.Close()) }
	for _, name := range names {
		c := config[name]
		if strings.TrimSpace(c.Directory) == "" || c.Visibility != media.Public && c.Visibility != media.Private || c.AllowAnonymousRead && c.Visibility != media.Public {
			return fail(fmt.Errorf("%w: local disk %q", media.ErrInvalid, name))
		}
		abs, e := filepath.Abs(c.Directory)
		if e != nil {
			return fail(e)
		}
		if e = os.MkdirAll(abs, 0700); e != nil {
			return fail(e)
		}
		root, e := filepath.EvalSymlinks(abs)
		if e != nil {
			return fail(e)
		}
		for prev, p := range roots {
			if overlaps(p, root) {
				return fail(fmt.Errorf("%w: local disk roots overlap (%q, %q)", media.ErrInvalid, prev, name))
			}
		}
		store, e := NewLocal(root)
		if e != nil {
			return fail(e)
		}
		roots[name] = root
		out.stores = append(out.stores, store)
		out.Disks[name] = media.Disk{Store: store, Prefix: c.Prefix, AllowPublic: c.Visibility == media.Public, AllowPrivate: c.Visibility == media.Private, PhysicallyPrivate: c.Visibility == media.Private, AllowAnonymousRead: c.AllowAnonymousRead}
	}
	return out, nil
}
func overlaps(a, b string) bool {
	inside := func(base, p string) bool {
		rel, e := filepath.Rel(base, p)
		return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return inside(a, b) || inside(b, a)
}
