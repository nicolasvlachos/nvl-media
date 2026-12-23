package conversions_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Use the journal digest to check derivative identity even when the size is unchanged.
// Always use the same registered thumbnail. Change the storage read, not the database.
func TestDerivativeIntegrity(t *testing.T) {
	for _, path := range []string{"generate", "queued", "expired", "copy", "copy-digest"} {
		for _, drift := range []string{"ok", "truncated", "long", "same-size", "missing", "close-error"} {
			t.Run(path+"/"+drift, func(t *testing.T) {
				var repo media.Repository
				var d readInterceptor
				now := time.Now()
				s, st, _ := setup(t, nil, nil, d.Install("public"), func(c *media.Config) { repo = c.Repo; c.Clock = func() time.Time { return now } })
				a := uploadLogo(t, s)
				v, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
				if e != nil {
					t.Fatal(e)
				}
				f, e := st.Open(ctx, v.Key)
				if e != nil {
					t.Fatal(e)
				}
				raw, e := io.ReadAll(f)
				f.Close()
				if e != nil {
					t.Fatal(e)
				}
				var expected string
				if e = repo.Read(ctx, func(tx media.ReadTx) error { o, e := tx.Object(a.Disk, v.Key); expected = o.ExpectedSHA256; return e }); e != nil || len(expected) != 64 {
					t.Fatal("missing journal digest", e)
				}
				d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
					if k != v.Key {
						return d.Store.Open(c, k)
					}
					body := bytes.Clone(raw)
					switch drift {
					case "truncated":
						body = body[:len(body)-1]
					case "long":
						body = append(body, 0)
					case "same-size":
						body[len(body)-1] ^= 1
					case "missing":
						return nil, media.ErrNotFound
					case "close-error":
						return failedSourceClose{bytes.NewReader(body)}, nil
					}
					return io.NopCloser(bytes.NewReader(body)), nil
				}
				var success bool
				switch path {
				case "generate":
					_, e = s.Generate(ctx, actor, a.ID, "thumb", 1)
					success = e == nil
				case "copy", "copy-digest":
					dst := media.UploadInput{Owner: invoice, Slot: "logo", Filename: "copy.png"}
					if path == "copy-digest" {
						dst.ExpectedSHA256 = expected
					}
					_, e = s.Copy(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"}, dst, nil)
					success = e == nil
					if drift != "ok" {
						page, err := s.Catalog(ctx, actor, "", 10)
						if err != nil || len(page.Assets) != 1 || page.Assets[0].ID != a.ID {
							t.Fatalf("rejected copy changed catalog: %d assets, err=%v", len(page.Assets), err)
						}
					}
				default:
					j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
					if err != nil {
						t.Fatal(err)
					}
					if path == "expired" {
						j.Attempts = j.MaxAttempts
						j.State = media.JobRunning
						j.LeaseToken = "lost"
						j.LeaseUntil = now.Add(-time.Second)
						if err = repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveJob(j) }); err != nil {
							t.Fatal(err)
						}
					}
					r, err := s.RunNext(ctx, actor)
					if err != nil || r.Job.ID != j.ID {
						t.Fatalf("claim %v", err)
					}
					success = r.Job.State == media.JobSucceeded
					t.Logf("state=%s code=%s", r.Job.State, r.Job.FailureCode)
				}
				if success != (drift == "ok") {
					t.Fatalf("unexpected success=%v for %s (%v)", success, drift, e)
				}
			})
		}
	}
}

type failedSourceClose struct{ io.Reader }

func (failedSourceClose) Close() error { return errors.New("fixture: read not confirmed on close") }

// A recovered status must not depend on a transient reader failure.
func TestRecoveryRead(t *testing.T) {
	for _, mode := range []string{"healthy", "timeout", "cancel", "unavailable", "missing", "wrong-size", "retry-after-error", "bounded-recovery"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			var d readInterceptor
			var repo media.Repository
			s, _, _ := setup(t, nil, nil, d.Install("public"), func(c *media.Config) { c.Clock = func() time.Time { return now }; repo = c.Repo })
			a := uploadLogo(t, s)
			v, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
			if e != nil {
				t.Fatal(e)
			}
			j, e := s.QueueConversion(ctx, actor, a.ID, "thumb")
			if e != nil {
				t.Fatal(e)
			}
			j.Attempts = j.MaxAttempts
			j.LeaseToken = "lost"
			j.State = media.JobRunning
			j.LeaseUntil = now.Add(-time.Minute)
			if e = repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveJob(j) }); e != nil {
				t.Fatal(e)
			}
			transient := errors.New("temporary unavailable")
			d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
				if k == v.Key {
					switch mode {
					case "timeout":
						return nil, context.DeadlineExceeded
					case "cancel":
						return nil, context.Canceled
					case "unavailable", "retry-after-error", "bounded-recovery":
						return nil, transient
					case "missing":
						return nil, media.ErrNotFound
					case "wrong-size":
						return io.NopCloser(bytes.NewReader([]byte{1})), nil
					}
				}
				return d.Store.Open(c, k)
			}
			r, err := s.RunNext(ctx, actor)
			info, e := s.ReadJob(ctx, actor, j.ID)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("state=%s attempts=%d code=%s returned=%v", info.State, info.Attempts, info.FailureCode, err)
			if info.Attempts != j.MaxAttempts {
				t.Fatal("extra attempt")
			}
			switch mode {
			case "healthy":
				if err != nil || r.Job.State != media.JobSucceeded {
					t.Fatal("lost success")
				}
			case "missing", "wrong-size":
				if info.State != media.JobFailed {
					t.Fatal("unproven completion")
				}
			case "bounded-recovery":
				for retry := 1; retry <= 3; retry++ {
					if err != nil || r.Job.State != media.JobPending || r.Job.Attempts != j.MaxAttempts || r.Job.FailureCode != "verification_deferred" || !r.Job.RunAt.After(now) {
						t.Fatalf("unbounded or immediate retry %d: %+v %v", retry, r, err)
					}
					if early, e := s.RunNext(ctx, actor); e != nil || early.Found {
						t.Fatal("retried before deadline", e)
					}
					now = r.Job.RunAt
					r, err = s.RunNext(ctx, actor)
				}
				if err != nil || r.Job.State != media.JobFailed || r.Job.FailureCode != "verification_unavailable" || r.Job.Attempts != j.MaxAttempts {
					t.Fatal("missing terminal status", r, err)
				}
				d.Read = nil
				if _, err = s.RetryJob(ctx, actor, j.ID); err != nil {
					t.Fatal(err)
				}
				r, err = s.RunNext(ctx, actor)
				if err != nil || r.Job.State != media.JobSucceeded || r.Job.Attempts != 1 {
					t.Fatal("operator retry", r, err)
				}
			case "retry-after-error":
				d.Read = nil
				now = now.Add(time.Hour)
				r, e = s.RunNext(ctx, actor)
				if e != nil || r.Job.ID != j.ID || r.Job.State != media.JobSucceeded {
					t.Fatalf("not recoverable after read recovered: found=%t err=%v", r.Found, e)
				}
			default:
				if info.State == media.JobFailed || info.State == media.JobSucceeded {
					t.Fatal("transient read decided durable outcome")
				}
			}
		})
	}
}

func TestAutoReplacement(t *testing.T) {
	for _, origin := range []bool{false, true} {
		for _, dest := range []bool{false, true} {
			for _, pin := range []bool{false, true} {
				for _, skip := range []bool{false, true} {
					t.Run(fmt.Sprintf("origin-%v/dest-%v/pin-%v/skip-%v", origin, dest, pin, skip), func(t *testing.T) {
						s, _, _ := setup(t, nil, nil, func(c *media.Config) {
							c.Slots["website"][0].AutoConvert = origin
							c.Slots["invoice"][0].AutoConvert = dest
						})
						a, e := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "original.png", Body: picture(t), SkipConversions: true})
						if e != nil {
							t.Fatal(e)
						}
						_, e = s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Filename: "reused.png", Body: picture(t), Deduplicate: true}, media.Placement{PinRevision: pin})
						if e != nil {
							t.Fatal(e)
						}
						if dest {
							r, e := s.RunNext(ctx, actor)
							if e != nil || r.Job.Revision != 1 || r.Job.State != media.JobSucceeded {
								t.Fatal("fixture", e)
							}
						}
						_, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "new.png", SkipConversions: skip})
						if e != nil {
							t.Fatal(e)
						}
						r, e := s.RunNext(ctx, actor)
						if e != nil {
							t.Fatal(e)
						}
						if r.Found && (r.Job.State != media.JobSucceeded || r.Job.Revision != 2) {
							t.Fatalf("unexpected job state %s", r.Job.State)
						}
						if r.Found != (!skip && (origin || dest && !pin)) {
							t.Fatalf("dynamic placement lost its requested automatic thumbnail, job=%v", r.Found)
						}
					})
				}
			}
		}
	}
}

func TestMigratedVariationDigest(t *testing.T) {
	var repo media.Repository
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { repo = c.Repo })
	a := uploadLogo(t, s)
	v, err := s.Generate(ctx, actor, a.ID, "thumb", 1)
	if err != nil {
		t.Fatal(err)
	}
	// The confirmed-writes migration marked historical live rows confirmed without inventing digests.
	if err = repo.Update(ctx, func(tx media.WriteTx) error {
		o, e := tx.Object(a.Disk, v.Key)
		if e != nil {
			return e
		}
		o.ExpectedSHA256 = ""
		return tx.SaveObject(o)
	}); err != nil {
		t.Fatal(err)
	}
	if got, e := s.Generate(ctx, actor, a.ID, "thumb", 1); e != nil || got.Key != v.Key {
		t.Fatal("size-only reuse", e)
	}
	request := media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"}
	destination := media.UploadInput{Owner: invoice, Slot: "logo", Filename: "copy.png", ExpectedSHA256: fmt.Sprintf("%064x", 0)}
	if _, e := s.Copy(ctx, actor, request, destination, nil); !errors.Is(e, media.ErrConflict) {
		t.Fatal("ignored caller digest", e)
	}
	destination.ExpectedSHA256 = ""
	if _, e := s.Copy(ctx, actor, request, destination, nil); e != nil {
		t.Fatal(e)
	}
}
