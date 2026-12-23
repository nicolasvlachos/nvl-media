package recovery_test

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

// No real deletes. The provider reports a contested key. A temporary database
// outage can interrupt the separate transaction that records the collision.
type contestedStore struct {
	media.Store
	putErr  error
	key     string
	deletes int
}

func (s *contestedStore) Put(_ context.Context, key string, _ io.Reader, _ int64, _ string) error {
	s.key = key
	return s.putErr
}
func (s *contestedStore) Delete(_ context.Context, key string) error {
	if s.key != key {
		return fmt.Errorf("wrong key")
	}
	s.deletes++
	return nil
}

type journalFaults struct {
	media.Repository
	fail bool
}
type journalFaultTx struct {
	media.WriteTx
	repo *journalFaults
}

var errJournalUnavailable = errors.New("simulated journal outage")

func (r *journalFaults) Update(c context.Context, fn func(media.WriteTx) error) error {
	return r.Repository.Update(c, func(tx media.WriteTx) error { return fn(&journalFaultTx{tx, r}) })
}
func (tx *journalFaultTx) SaveObject(v media.ObjectRecord) error {
	if tx.repo.fail && (v.State == media.ObjectProtected || v.WriteConfirmed) {
		return errJournalUnavailable
	}
	return tx.WriteTx.SaveObject(v)
}

func TestContestedStage(t *testing.T) {
	for _, kind := range []struct {
		name string
		err  error
	}{{"existing", media.ErrObjectExists}, {"concurrent", media.ErrWriteConflict}} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/outage-%v", kind.name, fail), func(t *testing.T) {
				now := time.Now()
				repo := &journalFaults{fail: fail}
				st := &contestedStore{putErr: kind.err}
				svc, _, _ := setup(t, nil, nil, func(c *media.Config) {
					c.Clock = func() time.Time { return now }
					c.StageTTL = time.Minute
					repo.Repository = c.Repo
					c.Repo = repo
					d := c.Disks["public"]
					st.Store = d.Store
					d.Store = st
					c.Disks["public"] = d
				})
				_, err := svc.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t)})
				if !errors.Is(err, kind.err) || errors.Is(err, errJournalUnavailable) != fail || st.key == "" {
					t.Fatalf("fixture: %v", err)
				}
				repo.fail = false
				var before media.ObjectState
				if err = repo.Read(ctx, func(tx media.ReadTx) error { v, e := tx.Object("public", st.key); before = v.State; return e }); err != nil {
					t.Fatal(err)
				}
				now = now.Add(2 * time.Minute)
				report, err := svc.Reconcile(ctx, actor, 10)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("state after collision=%s, delete requests=%d, removed=%d", before, st.deletes, report.Removed)
				if st.deletes != 0 || report.Removed != 0 {
					t.Fatal("cleanup attempted deletion of a contested object")
				}
			})
		}
	}
}

func TestLostFinalStatus(t *testing.T) {
	for _, op := range []string{"generate", "purge"} {
		for _, remaining := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/remaining-%d", op, remaining), func(t *testing.T) {
				now := time.Now()
				var repo *lostJobStatus
				svc, pub, _ := setup(t, nil, nil, func(c *media.Config) {
					repo = &lostJobStatus{Repository: c.Repo, Drop: true}
					c.Repo = repo
					c.Clock = func() time.Time { return now }
					c.WorkLease = time.Second
				})
				a := uploadLogo(t, svc)
				if op == "purge" {
					if e := svc.DeleteUnused(ctx, actor, a.ID); e != nil {
						t.Fatal(e)
					}
				} else if _, e := svc.QueueConversion(ctx, actor, a.ID, "thumb"); e != nil {
					t.Fatal(e)
				}
				var id media.JobID
				err := repo.Update(ctx, func(tx media.WriteTx) error {
					jobs, e := tx.DueJobs(now, 2)
					if e != nil {
						return e
					}
					if len(jobs) != 1 {
						return errors.New("expected a single job")
					}
					j := jobs[0]
					id = j.ID
					j.Attempts = j.MaxAttempts - remaining
					return tx.SaveJob(j)
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, e := svc.RunNext(ctx, actor); !errors.Is(e, errLostStatus) {
					t.Fatalf("expected status outage: %v", e)
				}
				if op == "generate" {
					d, e := svc.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"})
					if e != nil {
						t.Fatal(e)
					}
					n, e := io.Copy(io.Discard, d.Body)
					d.Body.Close()
					if e != nil || n != d.Size {
						t.Fatalf("committed variation unreadable: %v", e)
					}
				} else {
					r, e := pub.Open(ctx, a.Key)
					if e == nil {
						r.Close()
					}
					if !errors.Is(e, media.ErrNotFound) {
						t.Fatalf("source still present: %v", e)
					}
				}
				now = now.Add(2 * time.Second)
				r, e := svc.RunNext(ctx, actor)
				if e != nil || !r.Found || r.Job.ID != id {
					t.Fatalf("reclaim: %v", e)
				}
				t.Logf("side effect completed, job state %s code %q attempts %d", r.Job.State, r.Job.FailureCode, r.Job.Attempts)
				if r.Job.State != media.JobSucceeded {
					t.Fatal("confirmed durable outcome reported as failure after status loss")
				}
			})
		}
	}
}

func TestUncertainPut(t *testing.T) {
	for _, mode := range []string{"lost-provider-ack", "lost-journal-confirmation"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			var d hookStore
			repo := &journalFaults{}
			svc, _, _ := setup(t, nil, nil, d.Install, func(c *media.Config) {
				repo.Repository = c.Repo
				c.Repo = repo
				c.Clock = func() time.Time { return now }
				c.StageTTL = time.Minute
			})
			// In both cases the exclusive write actually reached storage.
			called := false
			d.Hook = func() error {
				called = true
				if mode == "lost-provider-ack" {
					return errJournalUnavailable
				}
				repo.fail = true
				return nil
			}
			_, err := svc.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t)})
			if !called || !errors.Is(err, errJournalUnavailable) {
				t.Fatalf("expected a lost acknowledgement, got %v", err)
			}
			repo.fail = false
			now = now.Add(48 * time.Hour)
			rep, err := svc.Reconcile(ctx, actor, 10)
			if err != nil || rep.Examined != 0 {
				t.Fatalf("unowned key considered for deletion %+v %v", rep, err)
			}
		})
	}
}

func TestFinalConversionEvidence(t *testing.T) {
	for _, mode := range []string{"missing", "replaced-bytes", "denied", "expired", "retired"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			var repo media.Repository
			var d readInterceptor
			denied := false
			auth := media.AuthorizerFunc(func(_ context.Context, _ media.Actor, action media.Action, _ media.Target) error {
				if denied && action == media.ConvertAction {
					return media.ErrForbidden
				}
				return nil
			})
			s, pub, _ := setup(t, auth, nil, d.Install("public"), func(c *media.Config) {
				repo = c.Repo
				c.Clock = func() time.Time { return now }
				c.WorkLease = time.Second
			})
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
			if e = repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveJob(j) }); e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "missing":
				if e = pub.Delete(ctx, v.Key); e != nil {
					t.Fatal(e)
				}
			case "denied":
				denied = true
			case "retired":
				if _, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "r2.png"}); e != nil {
					t.Fatal(e)
				}
			default:
				d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
					if k == v.Key {
						if mode == "expired" {
							now = now.Add(2 * time.Second)
						} else {
							return io.NopCloser(bytes.NewReader(make([]byte, v.Size))), nil
						}
					}
					return d.Store.Open(c, k)
				}
			}
			r, e := s.RunNext(ctx, actor)
			switch mode {
			case "denied", "expired":
				want := media.ErrForbidden
				if mode == "expired" {
					want = media.ErrStale
				}
				if !errors.Is(e, want) {
					t.Fatalf("expected %v, got %+v %v", want, r, e)
				}
				denied = false
				d.Read = nil
				now = now.Add(time.Minute)
				r, e = s.RunNext(ctx, actor)
				if e != nil || r.Job.State != media.JobSucceeded {
					t.Fatalf("could not resume verification %+v %v", r, e)
				}
			case "retired":
				if e != nil || r.Job.State != media.JobSucceeded || r.Job.FailureCode != "obsolete" {
					t.Fatalf("retired revision %+v %v", r, e)
				}
			default:
				if e != nil || r.Job.State != media.JobFailed || r.Job.FailureCode != "attempts_exhausted" {
					t.Fatalf("bad evidence accepted %+v %v", r, e)
				}
			}
			if r.Job.Attempts != j.MaxAttempts || r.Job.LeaseToken != "" {
				t.Fatal("attempt count or lease changed")
			}
		})
	}
}

func TestIncompletePurgeEvidence(t *testing.T) {
	var repo media.Repository
	now := time.Now()
	denied := false
	auth := media.AuthorizerFunc(func(_ context.Context, _ media.Actor, action media.Action, _ media.Target) error {
		if denied && action == media.PurgeAction {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) { repo = c.Repo; c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	v, err := s.Generate(ctx, actor, a.ID, "thumb", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteUnused(ctx, actor, a.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeDeleted(ctx, actor, a.ID); err != nil {
		t.Fatal(err)
	}
	err = repo.Update(ctx, func(tx media.WriteTx) error {
		row, e := tx.Object(a.Disk, v.Key)
		if e != nil {
			return e
		}
		row.State = media.ObjectGarbage
		if e = tx.SaveObject(row); e != nil {
			return e
		}
		jobs, e := tx.DueJobs(now, 1)
		if e != nil {
			return e
		}
		j := jobs[0]
		j.Attempts = j.MaxAttempts
		j.State = media.JobRunning
		j.LeaseToken = "lost"
		return tx.SaveJob(j)
	})
	if err != nil {
		t.Fatal(err)
	}
	denied = true
	if _, err = s.RunNext(ctx, actor); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("missing purge authorization %v", err)
	}
	denied = false
	r, err := s.RunNext(ctx, actor)
	if err != nil || r.Job.State != media.JobFailed || r.Job.FailureCode != "attempts_exhausted" {
		t.Fatalf("incomplete derivative purge %+v %v", r, err)
	}
}
