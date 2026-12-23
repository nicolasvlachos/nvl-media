package uploads_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestMultipartPartErrors(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, pin := range []bool{false, true} {
			for _, mode := range []string{"open-error", "read-error", "close-error"} {
				for _, part := range []int{1, 2, 3} {
					t.Run(fmt.Sprintf("queue-%t/pinned-%t/%s/part-%d", queued, pin, mode, part), func(t *testing.T) {
						now := time.Unix(1789000000, 123456789)
						var d readInterceptor
						tmp := t.TempDir()
						s, _, _ := setup(t, nil, nil, d.Install("private"), func(c *media.Config) {
							c.Clock = func() time.Time { return now }
							c.StagingDisk = "private"
							c.TempDir = tmp
							c.Slots["user"][0].MaxBytes = 1 << 20
						})
						const chunk = 64 << 10
						content := append(bytes.Repeat([]byte("x"), chunk), bytes.Repeat([]byte("y"), chunk)...)
						content = append(content, 'z')
						copy(content, "%PDF-1.6 original")
						digest := func(buf []byte) string { return fmt.Sprintf("%x", sha256.Sum256(buf)) }
						v, e := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "file.pdf", Size: int64(len(content)), PartSize: chunk, TTL: time.Hour, SHA256: digest(content)})
						if e != nil {
							t.Fatal(e)
						}
						for _, n := range []int{3, 1, 2} {
							b := content[(n-1)*chunk : min(n*chunk, len(content))]
							if _, e := s.PutPart(ctx, actor, v.ID, n, digest(b), bytes.NewReader(b)); e != nil {
								t.Fatal(e)
							}
						}
						placement := media.Placement{PinRevision: pin}
						if queued {
							if _, e := s.QueueMultipartCompletion(ctx, actor, v.ID, placement); e != nil {
								t.Fatal(e)
							}
						}
						opened, closed := 0, 0
						d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
							opened++
							fault := "ok"
							if opened == part {
								fault = mode
							}
							if fault == "open-error" {
								return nil, io.ErrUnexpectedEOF
							}
							r, e := d.Store.Open(c, k)
							if e != nil {
								return nil, e
							}
							return &observedSource{r, &closed, fault}, nil
						}
						if queued {
							w, e := s.RunNext(ctx, actor)
							if e != nil || w.Job.State != media.JobPending || w.Job.FailureCode != "retryable_failure" {
								t.Fatal("failed attempt", w.Job.State, e)
							}
							now = now.Add(2 * time.Second)
						} else if _, e := s.CompleteMultipart(ctx, actor, v.ID, &placement); !errors.Is(e, io.ErrUnexpectedEOF) {
							t.Fatal("missing error", e)
						}
						d.Read = nil
						want := part
						if mode == "open-error" {
							want--
						}
						if opened != part || closed != want {
							t.Fatal("wrong reader count", opened, closed)
						}
						if files, e := os.ReadDir(tmp); e != nil || len(files) != 0 {
							t.Fatal("spool leak", e)
						}
						if status, e := s.MultipartStatus(ctx, actor, v.ID); e != nil || status.State != media.UploadReceiving || len(status.Received) != 3 {
							t.Fatal("lost part", e)
						}
						if rows, e := s.ListSlot(ctx, actor, user, "documents"); e != nil || len(rows) != 0 {
							t.Fatal("published despite error", e)
						}
						if queued {
							w, e := s.RunNext(ctx, actor)
							if e != nil || w.Job.State != media.JobSucceeded || w.Job.Attempts != 2 {
								t.Fatal("retry", e)
							}
						}
						result, e := s.CompleteMultipart(ctx, actor, v.ID, &placement)
						if e != nil {
							t.Fatal(e)
						}
						if result.Asset.SHA256 != digest(content) || (result.Attachment.PinnedRevision == 1) != pin {
							t.Fatal("receipt")
						}
						if rows, e := s.ListSlot(ctx, actor, user, "documents"); e != nil || len(rows) != 1 {
							t.Fatal("publication count", e)
						}
					})
				}
			}
		}
	}
}
