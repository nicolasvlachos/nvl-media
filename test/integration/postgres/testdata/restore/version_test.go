package restore

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

// Compile this test against each checkout in turn. Only PostgreSQL and the
// media directory survive the process boundary.
func TestVersionSwitch(t *testing.T) {
	phase := os.Getenv("NVL_SWITCH")
	if phase == "" {
		t.Skip("requires the version switch launcher")
	}
	c := t.Context()
	s, db, stop := openService(t, c, "version_media", filepath.Join(os.Getenv("NVL_RESTORE_SOCKET"), "objects"))
	defer stop()
	source := func(rev uint8) []byte {
		im := image.NewRGBA(image.Rect(0, 0, 20, 16))
		im.Set(0, 0, color.RGBA{R: rev * 50, A: 255})
		var b bytes.Buffer
		must(t, png.Encode(&b, im))
		return b.Bytes()
	}
	if phase != "rollback" {
		must(t, postgres.New(db).Migrate(c))
	}
	if phase == "seed" {
		a, e := s.UploadAndAttach(c, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "first.png", Body: bytes.NewReader(source(1))}, media.Placement{})
		must(t, e)
		_, e = s.Attach(c, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.Asset.ID, PinRevision: true})
		must(t, e)
		_, e = s.QueueConversion(c, actor, a.Asset.ID, "thumb")
		must(t, e)
		return
	}
	read := func(owner media.OwnerRef, rev media.Revision) media.AssetID {
		list, err := s.ListSlotMedia(c, actor, owner, "logo")
		must(t, err)
		if len(list) != 1 || list[0].Asset.Revision != rev {
			t.Fatal("unexpected placement", owner, rev)
		}
		d, err := s.OpenDownload(c, actor, media.DownloadRequest{Owner: owner, Slot: "logo", AttachmentID: list[0].Attachment.ID})
		must(t, err)
		b, err := io.ReadAll(d.Body)
		must(t, err)
		must(t, d.Body.Close())
		if !bytes.Equal(b, source(uint8(rev))) {
			t.Fatal("source changed", rev)
		}
		return list[0].Asset.ID
	}
	id := read(invoice, 1)
	if phase == "upgrade" {
		if read(site, 1) != id {
			t.Fatal("lost association")
		}
		j, e := s.RunNext(c, actor)
		must(t, e)
		if !j.Found || j.Job.State != media.JobSucceeded || j.Job.AssetID != id {
			t.Fatal("lost pending job")
		}
		_, e = s.ReplaceSource(c, actor, media.ReplaceInput{AssetID: id, ExpectedRevision: 1, Filename: "second.png", Body: bytes.NewReader(source(2))})
		must(t, e)
		_, e = s.Generate(c, actor, id, "thumb", 2)
		must(t, e)
	}
	if read(site, 2) != id || read(invoice, 1) != id {
		t.Fatal("changed identity")
	}
	for _, owner := range []media.OwnerRef{site, invoice} {
		placements, e := s.ListSlotMedia(c, actor, owner, "logo")
		must(t, e)
		if len(placements) != 1 || len(placements[0].Variations) != 1 || placements[0].Variations[0].SourceRevision != placements[0].Asset.Revision {
			t.Fatal("lost variation")
		}
	}
}
