package testkit

import (
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func SeedLibrary(t *testing.T, s *media.Service, o media.OwnerRef, names ...string) map[string]media.AssetID {
	t.Helper()
	ids := map[string]media.AssetID{}
	for _, name := range names {
		a, e := s.Upload(Ctx, Actor, media.UploadInput{Owner: o, Slot: "logo", Filename: name, Body: Picture(t)})
		if e != nil {
			t.Fatal(e)
		}
		ids[name] = a.ID
	}
	return ids
}
