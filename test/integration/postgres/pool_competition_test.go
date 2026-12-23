package integration_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestPoolCompetition(t *testing.T) {
	for _, mode := range []string{"attach", "replace", "same-revision", "delete-or-attach", "migration", "relocate-and-edit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			store, e := storage.NewLocal(t.TempDir())
			must(t, e)
			defer store.Close()
			owner := media.OwnerRef{Type: "user", ID: "one"}
			actor := media.Actor{Type: "system", ID: "fixture"}
			var onScan func() error
			conf := media.Config{
				Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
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
				Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error {
					if _, err := io.Copy(io.Discard, r); err != nil {
						return err
					}
					if onScan != nil {
						return onScan()
					}
					return nil
				}),
				Disks:    map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
				Slots:    map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}},
				StageTTL: time.Minute,
			}
			const n = 6
			services := make([]*media.Service, n)
			repos := make([]*postgres.Repository, n)
			for i := range services {
				pool := stdlib.OpenDB(*cfg)
				defer pool.Close()
				repos[i] = postgres.New(pool)
				conf.Repo = repos[i]
				services[i], e = media.New(conf)
				must(t, e)
			}
			if mode != "migration" {
				must(t, repos[0].Migrate(ctx))
			}
			if mode == "relocate-and-edit" {
				a, err := services[0].Upload(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\nfirst")})
				must(t, err)
				name, tags := "approved.pdf", []string{"approved"}
				onScan = func() error {
					_, err := services[1].UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name, Tags: &tags})
					return err
				}
				moved, err := services[0].Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: owner, Slot: "docs"})
				must(t, err)
				got, err := services[1].ReadAsset(ctx, actor, a.ID)
				must(t, err)
				if got.Filename != name || moved.Filename != name || got.Revision != 2 || strings.Join(got.Presentation.Tags, ",") != "approved" {
					t.Fatalf("relocated revision lost a committed edit: %+v", got)
				}
				return
			}
			inputs := make([]media.AttachInput, n)
			if mode != "migration" {
				for i := range inputs {
					if i > 0 && (mode == "same-revision" || mode == "delete-or-attach") {
						inputs[i] = inputs[0]
						continue
					}
					file, err := services[i].Upload(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader(fmt.Sprintf("%%PDF-1.7\n%d", i))})
					must(t, err)
					inputs[i] = media.AttachInput{Owner: owner, Slot: "docs", AssetID: file.ID}
				}
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, n)
			for i, s := range services {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					switch mode {
					case "migration":
						errs[i] = repos[i].Migrate(ctx)
					case "attach":
						_, errs[i] = s.Attach(ctx, actor, inputs[i])
					case "replace":
						_, errs[i] = s.ReplaceSingle(ctx, actor, inputs[i])
					case "same-revision":
						_, errs[i] = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: inputs[i].AssetID, ExpectedRevision: 1, Filename: "second.pdf", Body: strings.NewReader(fmt.Sprintf("%%PDF-1.7\nedit %d", i))})
					case "delete-or-attach":
						if i%2 == 0 {
							errs[i] = s.DeleteUnused(ctx, actor, inputs[i].AssetID)
						} else {
							_, errs[i] = s.Attach(ctx, actor, inputs[i])
						}
					}
				}()
			}
			close(start)
			wg.Wait()
			wins := 0
			for _, err := range errs {
				if err == nil {
					wins++
					continue
				}
				if mode == "attach" && errors.Is(err, media.ErrLimit) || mode == "same-revision" && errors.Is(err, media.ErrStale) || mode == "delete-or-attach" && (errors.Is(err, media.ErrInUse) || errors.Is(err, media.ErrNotFound)) {
					continue
				}
				t.Fatal(err)
			}
			rows, e := services[0].ListSlotMedia(ctx, actor, owner, "docs")
			must(t, e)
			t.Logf("successful calls=%d final attachments=%d", wins, len(rows))
			switch mode {
			case "migration":
				if wins != n || len(rows) != 0 {
					t.Fatal("concurrent migration")
				}
			case "same-revision":
				a, e := services[1].ReadAsset(ctx, actor, inputs[0].AssetID)
				must(t, e)
				if a.Revision != 2 || wins != 1 {
					t.Fatal("stale replacement committed")
				}
			case "delete-or-attach":
				_, e := services[1].ReadAsset(ctx, actor, inputs[0].AssetID)
				if wins != n/2 || !(e == nil && len(rows) == 1 || errors.Is(e, media.ErrNotFound) && len(rows) == 0) {
					t.Fatal("invalid combined state")
				}
			default:
				if len(rows) != 1 || mode == "attach" && wins != 1 || mode == "replace" && wins != n {
					t.Fatal("one-file slot not serialized")
				}
			}
		})
	}
}
