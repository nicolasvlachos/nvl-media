package uploads_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestChunkBoundaries(t *testing.T) {
	const part = 64 << 10
	for _, size := range []int{part - 1, part, part + 1, part*2 - 1, part * 2, part*2 + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; c.Slots["user"][0].MaxBytes = int64(size) })
			data := make([]byte, size)
			for i := range data {
				data[i] = byte('A' + i%23)
			}
			copy(data, "%PDF-1.7\n")
			sum := func(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }
			v, err := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "receipt.pdf", Size: int64(size), PartSize: part, SHA256: sum(data), TTL: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			for n := (size + part - 1) / part; n > 0; n-- {
				b := data[(n-1)*part : min(n*part, size)]
				for i := 0; i < 2; i++ {
					if _, err = s.PutPart(ctx, actor, v.ID, n, sum(b), bytes.NewReader(b)); err != nil {
						t.Fatal(err)
					}
				}
			}
			id, err := s.QueueMultipartCompletion(ctx, actor, v.ID, media.Placement{PinRevision: true})
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.RunNext(ctx, actor)
			if err != nil || result.Job.ID != id || result.Job.State != media.JobSucceeded {
				t.Fatalf("job %s %v", result.Job.State, err)
			}
			out, err := s.CompleteMultipart(ctx, actor, v.ID, &media.Placement{PinRevision: true})
			if err != nil {
				t.Fatal(err)
			}
			d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: out.Attachment.ID})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Body.Close()
			got, err := io.ReadAll(d.Body)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("download length %d err=%v", len(got), err)
			}
		})
	}
}

func TestOccupiedSlotRecovery(t *testing.T) {
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private"; c.Clock = func() time.Time { return now } })
	id := stageDocument(t, s)
	j, err := s.QueueMultipartCompletion(ctx, actor, id, media.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	prior := uploadPDF(t, s)
	placement := attach(t, s, user, "documents", prior.ID)
	first, err := s.RunNext(ctx, actor)
	if err != nil || first.Job.ID != j || first.Job.State != media.JobPending {
		t.Fatalf("expected a retry for full slot %v %v", first.Job.State, err)
	}
	rows, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(rows) != 1 || rows[0].ID != placement.ID {
		t.Fatal("existing attachment changed")
	}
	if err = s.Detach(ctx, actor, user, "documents", placement.ID); err != nil {
		t.Fatal(err)
	}
	now = first.Job.RunAt
	second, err := s.RunNext(ctx, actor)
	if err != nil || second.Job.ID != j || second.Job.State != media.JobSucceeded || second.Job.Attempts != 2 {
		t.Fatalf("retry %v %v", second.Job.State, err)
	}
	rows, err = s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(rows) != 1 || rows[0].AssetID == prior.ID {
		t.Fatal("new attachment missing")
	}
}
