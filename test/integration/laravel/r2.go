//go:build nvl_r2

package main

import (
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/test/integration/r2"
)

func hostDisks(_ string) (map[string]media.Disk, func(), error) {
	d, e := r2.Disks()
	return d, func() {}, e
}
