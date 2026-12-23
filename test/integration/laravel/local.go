//go:build !nvl_r2

package main

import (
	"path/filepath"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func hostDisks(root string) (map[string]media.Disk, func(), error) {
	disks, err := storage.OpenLocalDisks(map[string]storage.LocalDiskConfig{
		"pub":   {Directory: filepath.Join(root, "pub"), Visibility: media.Public, AllowAnonymousRead: true},
		"priv":  {Directory: filepath.Join(root, "priv"), Visibility: media.Private},
		"parts": {Directory: filepath.Join(root, "parts"), Visibility: media.Private},
	})
	if err != nil {
		return nil, nil, err
	}
	return disks.Disks, func() { disks.Close() }, nil
}
