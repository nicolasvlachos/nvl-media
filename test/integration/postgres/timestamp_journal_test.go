package integration_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestPersistedClock(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db1, db2 := stdlib.OpenDB(*cfg), stdlib.OpenDB(*cfg)
	defer db1.Close()
	defer db2.Close()
	first, other := postgres.New(db1), postgres.New(db2)
	must(t, first.Migrate(ctx))
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	d, e := storage.NewLocal(t.TempDir())
	must(t, e)
	defer d.Close()
	start := time.Date(2026, 12, 20, 11, 45, 0, 0, time.UTC)
	now := start
	makeService := func(r media.Repository) *media.Service {
		s, e := media.New(media.Config{Repo: r, Clock: func() time.Time { return now }, Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != actor {
				return media.ErrForbidden
			}
			return nil
		}),
			Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
				if o != owner {
					return media.ErrNotFound
				}
				return nil
			}),
			Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
			Disks:   map[string]media.Disk{"private": {Store: d, AllowPrivate: true, PhysicallyPrivate: true}},
			Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 50, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
		must(t, e)
		return s
	}
	s, reader := makeService(first), makeService(other)
	for _, op := range []string{"upload", "patch", "replace", "relocate", "pin"} {
		for _, ns := range []int{0, 1, 499, 999, 1000} {
			t.Run(fmt.Sprintf("%s/%dns", op, ns), func(t *testing.T) {
				now = start
				if op == "upload" || op == "pin" {
					now = now.Add(time.Duration(ns))
				}
				item, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.6 original")}, media.Placement{PinRevision: op == "pin"})
				must(t, e)
				a := item.Asset
				expected := a.UpdatedAt
				now = start.Add(time.Minute + time.Duration(ns))
				switch op {
				case "patch":
					name := "new.pdf"
					m, e := s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name})
					must(t, e)
					expected = m.UpdatedAt
				case "replace":
					v, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: strings.NewReader("%PDF-1.6 new"), Filename: "second.pdf"})
					must(t, e)
					expected = v.UpdatedAt
				case "relocate":
					must(t, s.Detach(ctx, actor, owner, "docs", item.Attachment.ID))
					v, e := s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, Owner: owner, Slot: "docs", ExpectedRevision: 1})
					must(t, e)
					expected = v.UpdatedAt
				case "pin":
					expected = item.Attachment.Pin.UpdatedAt
				}
				got, e := reader.ReadAsset(ctx, actor, a.ID)
				must(t, e)
				if op == "pin" {
					us, e := reader.ListSlotMedia(ctx, actor, owner, "docs")
					must(t, e)
					found := false
					for _, u := range us {
						if u.Asset.ID == a.ID {
							found = true
							got = u.Asset
						}
					}
					if !found {
						t.Fatal("missing pin on second pool")
					}
				}
				if !got.UpdatedAt.Equal(expected) {
					t.Fatalf("persisted minus returned = %v", got.UpdatedAt.Sub(expected))
				}
			})
		}
	}
}

func TestJournalQueue(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db1, db2 := stdlib.OpenDB(*cfg), stdlib.OpenDB(*cfg)
	defer db1.Close()
	defer db2.Close()
	repo, other := postgres.New(db1), postgres.New(db2)
	must(t, repo.Migrate(ctx))
	now := time.Now().UTC().Truncate(time.Second)
	for _, state := range []media.ObjectState{media.ObjectStaging, media.ObjectProtected, media.ObjectGarbage, media.ObjectRemoved, media.ObjectLive} {
		for _, confirmed := range []bool{false, true} {
			for _, delta := range []int{-1, 0, 1} {
				t.Run(fmt.Sprintf("%s/confirmed-%v/delta-%d", state, confirmed, delta), func(t *testing.T) {
					key := fmt.Sprintf("%s-%t-%d", state, confirmed, delta)
					obj := media.ObjectRecord{State: state, Disk: "disk", Key: key, CreatedAt: now.Add(-time.Hour), NotBefore: now.Add(time.Duration(delta) * time.Microsecond), WriteConfirmed: confirmed}
					if confirmed {
						obj.ExpectedSHA256 = strings.Repeat("a", 64)
					}
					must(t, repo.Update(ctx, func(tx media.WriteTx) error { return tx.InsertObject(obj) }))
					must(t, other.Read(ctx, func(tx media.ReadTx) error {
						o, e := tx.Object("disk", key)
						if e != nil {
							return e
						}
						if o.State != state || o.WriteConfirmed != confirmed || o.ExpectedSHA256 != obj.ExpectedSHA256 {
							t.Error("journal round trip lost state")
						}
						due, e := tx.DueObjects(now, 100)
						if e != nil {
							return e
						}
						seen := false
						for _, row := range due {
							if row.Key == key {
								seen = true
							}
						}
						if seen != (confirmed && delta <= 0 && state != media.ObjectProtected && state != media.ObjectLive) {
							t.Error("wrong cleanup eligibility")
						}
						return nil
					}))
				})
			}
		}
	}
}

func TestVerificationBudgetAcrossPools(t *testing.T) {
	ctx, cfg := isolatedPostgres(t)
	db1, db2 := stdlib.OpenDB(*cfg), stdlib.OpenDB(*cfg)
	defer db1.Close()
	defer db2.Close()
	first, other := postgres.New(db1), postgres.New(db2)
	must(t, first.Migrate(ctx))
	now := time.Now().UTC().Truncate(time.Microsecond)
	j := media.Job{ID: "bbac4103-2022-4c93-8a61-64acdfdfc1c5", Kind: media.GenerateJob, State: media.JobPending, Attempts: 5, MaxAttempts: 5, RunAt: now, LeaseUntil: now}
	must(t, first.Update(ctx, func(tx media.WriteTx) error { return tx.InsertJob(j) }))
	must(t, other.Update(ctx, func(tx media.WriteTx) error {
		got, err := tx.Job(j.ID)
		if err != nil {
			return err
		}
		if got.VerificationFailures != 0 {
			t.Error("legacy job has a verification failure")
		}
		got.FailureCode = "verification_deferred"
		got.VerificationFailures = 2
		return tx.SaveJob(got)
	}))
	must(t, first.Read(ctx, func(tx media.ReadTx) error {
		due, err := tx.DueJobs(now, 1)
		if err != nil {
			return err
		}
		if len(due) != 1 || due[0].VerificationFailures != 2 || due[0].Attempts != j.MaxAttempts || due[0].FailureCode != "verification_deferred" {
			t.Fatal("verification budget did not survive reloading")
		}
		return nil
	}))
}
