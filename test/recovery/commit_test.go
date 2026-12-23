package recovery_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Fail the transaction's acknowledgement after the wrapped repository commits,
// or inject the same error before commit to exercise an actual rollback.
type ackFaultRepo struct {
	media.Repository
	armed, rollback, fired bool
}
type ackFaultTx struct {
	media.WriteTx
	effect bool
}

func (t *ackFaultTx) InsertVariation(v media.Variation) error {
	t.effect = true
	return t.WriteTx.InsertVariation(v)
}
func (t *ackFaultTx) SaveUploadSession(v media.UploadSession) error {
	t.effect = t.effect || v.State == media.UploadFinished
	return t.WriteTx.SaveUploadSession(v)
}
func (t *ackFaultTx) SaveObject(v media.ObjectRecord) error {
	t.effect = t.effect || v.State == media.ObjectRemoved
	return t.WriteTx.SaveObject(v)
}

var lostCommitReply = errors.New("simulated transaction acknowledgement loss")

func (r *ackFaultRepo) Update(c context.Context, f func(media.WriteTx) error) error {
	fire := false
	err := r.Repository.Update(c, func(t media.WriteTx) error {
		w := &ackFaultTx{WriteTx: t}
		if e := f(w); e != nil {
			return e
		}
		if r.armed && w.effect {
			r.armed = false
			r.fired = true
			fire = true
			if r.rollback {
				return lostCommitReply
			}
		}
		return nil
	})
	if err == nil && fire {
		return lostCommitReply
	}
	return err
}
func TestCommitOutcome(t *testing.T) {
	for _, op := range []string{"generate", "purge", "complete"} {
		for _, remaining := range []int{1, 2} {
			for _, rollback := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/remaining-%d/rollback-%v", op, remaining, rollback), func(t *testing.T) {
					now := time.Now()
					repo := &ackFaultRepo{rollback: rollback}
					s, pub, _ := setup(t, nil, nil, func(c *media.Config) {
						repo.Repository = c.Repo
						c.Repo = repo
						c.StagingDisk = "private"
						c.Clock = func() time.Time { return now }
					})
					var a media.Asset
					var sid media.UploadID
					var err error
					if op == "complete" {
						sid = stageDocument(t, s)
						_, err = s.QueueMultipartCompletion(ctx, actor, sid, media.Placement{})
					} else {
						a = uploadLogo(t, s)
						if op == "purge" {
							err = s.DeleteUnused(ctx, actor, a.ID)
						} else {
							_, err = s.QueueConversion(ctx, actor, a.ID, "thumb")
						}
					}
					if err != nil {
						t.Fatal(err)
					}
					err = repo.Update(ctx, func(tx media.WriteTx) error {
						rows, e := tx.DueJobs(now, 2)
						if e != nil {
							return e
						}
						if len(rows) != 1 {
							return errors.New("expected exactly one fixture job")
						}
						j := rows[0]
						j.Attempts = j.MaxAttempts - remaining
						return tx.SaveJob(j)
					})
					if err != nil {
						t.Fatal(err)
					}
					repo.armed = true
					v, e := s.RunNext(ctx, actor)
					if e != nil || !repo.fired || !v.Found {
						t.Fatalf("fault did not fire %v", e)
					}
					if v.Job.State == media.JobPending {
						now = now.Add(24 * time.Hour / 48)
						v, e = s.RunNext(ctx, actor)
						if e != nil || !v.Found {
							t.Fatal("missing second attempt", e)
						}
					}
					committed := !rollback || remaining > 1
					switch op {
					case "generate":
						body, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"})
						if (err == nil) != committed {
							t.Fatalf("unexpected derivative state: %v", err)
						}
						if err == nil {
							n, e := io.Copy(io.Discard, body.Body)
							body.Body.Close()
							if e != nil || n != body.Size {
								t.Fatal("truncated thumbnail")
							}
						}
					case "complete":
						session, err := s.MultipartStatus(ctx, actor, sid)
						if err != nil || (session.State == media.UploadFinished) != committed {
							t.Fatalf("unexpected session state %s %v", session.State, err)
						}
					case "purge":
						f, e := pub.Open(ctx, a.Key)
						if e == nil {
							f.Close()
						}
						if !errors.Is(e, media.ErrNotFound) {
							t.Fatal("expected storage removal")
						}
						if err = repo.Read(ctx, func(tx media.ReadTx) error {
							o, e := tx.Object(a.Disk, a.Key)
							if (o.State == media.ObjectRemoved) != committed {
								t.Errorf("journal state %s", o.State)
							}
							return e
						}); err != nil {
							t.Fatal(err)
						}
					}
					if (v.Job.State == media.JobSucceeded) != committed {
						t.Fatalf("committed %v, job %s %s", committed, v.Job.State, v.Job.FailureCode)
					}
				})
			}
		}
	}
}
