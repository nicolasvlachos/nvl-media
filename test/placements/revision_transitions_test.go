package placements_test

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestRevisionTransitions(t *testing.T) {
	for _, entry := range []string{"attach", "single", "sync"} {
		for _, promote := range []int{0, 1, 2, 3} {
			for _, owner := range []media.OwnerRef{website, invoice} {
				for _, auto := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/pin-%d/auto-%t", entry, owner.Type, promote, auto), func(t *testing.T) {
						s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Slots[owner.Type][0].AutoConvert = auto })
						var id media.AssetID
						var placement media.AttachmentID
						sources := map[int][]byte{}
						for rev := 1; rev <= 4; rev++ {
							var buf bytes.Buffer
							src := image.NewNRGBA(image.Rect(0, 0, 12+rev, 11))
							src.Set(2, 1, color.NRGBA{B: uint8(50 * rev), A: 255})
							if e := png.Encode(&buf, src); e != nil {
								t.Fatal(e)
							}
							sources[rev] = buf.Bytes()
							name := fmt.Sprintf("v%d.png", rev)
							if rev == 1 {
								a, e := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: name, Body: &buf})
								if e != nil {
									t.Fatal(e)
								}
								id = a.ID
							} else {
								if _, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: id, ExpectedRevision: media.Revision(rev - 1), Filename: name, Body: &buf}); e != nil {
									t.Fatal(e)
								}
							}
							tags := []string{fmt.Sprintf("v%d", rev)}
							if _, e := s.UpdateMetadata(ctx, actor, id, media.MetadataPatch{Tags: &tags}); e != nil {
								t.Fatal(e)
							}
							tags[0] = "mutated"
							in := media.AttachInput{Owner: owner, Slot: "logo", AssetID: id, PinRevision: promote > 0 && rev >= promote, Metadata: map[string]string{"version": name}}
							var u media.Attachment
							var e error
							switch entry {
							case "attach":
								u, e = s.Attach(ctx, actor, in)
							case "single":
								u, e = s.ReplaceSingle(ctx, actor, in)
							case "sync":
								var rows []media.Attachment
								rows, e = s.Sync(ctx, actor, owner, "logo", []media.AttachInput{in})
								if e == nil {
									if len(rows) != 1 {
										t.Fatal(len(rows))
									}
									u = rows[0]
								}
							}
							if e != nil {
								t.Fatal(e)
							}
							if rev == 1 {
								placement = u.ID
							} else if u.ID != placement {
								t.Fatal("identity changed")
							}
							in.Metadata["version"] = "mutated"
							if u.Pin != nil {
								u.Pin.Filename = "mutated.png"
							}
							want := rev
							if promote > 0 && rev >= promote {
								want = promote
							}
							w, e := s.RunNext(ctx, actor)
							if e != nil {
								t.Fatal(e)
							}
							expectJob := auto && (owner == website || rev > 1 && want == rev)
							if w.Found != expectJob || w.Found && (int(w.Job.Revision) != rev || w.Job.State != media.JobSucceeded) {
								t.Fatalf("revision %d scheduled=%t expected=%t", rev, w.Found, expectJob)
							}
							if w, e = s.RunNext(ctx, actor); e != nil || w.Found {
								t.Fatal("duplicate job", e)
							}
							rows, e := s.ListSlotMedia(ctx, actor, owner, "logo")
							if e != nil || len(rows) != 1 {
								t.Fatal("slot", e)
							}
							row := rows[0]
							if row.Asset.Revision != media.Revision(want) || row.Asset.Filename != fmt.Sprintf("v%d.png", want) || len(row.Asset.Presentation.Tags) != 1 || row.Asset.Presentation.Tags[0] != fmt.Sprintf("v%d", want) {
								t.Fatalf("effective revision=%d want %d", row.Asset.Revision, want)
							}
							if entry == "sync" && row.Attachment.Metadata["version"] != name {
								t.Fatal("sync metadata")
							}
							expectedVariation := auto && (owner == website || want > 1)
							if (len(row.Variations) == 1) != expectedVariation {
								t.Fatal("wrong variation count", len(row.Variations))
							}
							req := media.DownloadRequest{Owner: owner, Slot: "logo", AttachmentID: placement}
							d, e := s.OpenDownload(ctx, actor, req)
							if e != nil {
								t.Fatal(e)
							}
							body, e := io.ReadAll(d.Body)
							if e = errors.Join(e, d.Body.Close()); e != nil || !bytes.Equal(body, sources[want]) {
								t.Fatal("original", e)
							}
							req.Label = "thumb"
							v, e := s.OpenDownload(ctx, actor, req)
							if expectedVariation {
								if e != nil {
									t.Fatal(e)
								}
								v.Body.Close()
								if int(v.Revision) != want {
									t.Fatal("wrong thumbnail revision")
								}
							} else if !errors.Is(e, media.ErrNotFound) {
								t.Fatalf("missing thumbnail returned %v", e)
							}
						}
					})
				}
			}
		}
	}
}
