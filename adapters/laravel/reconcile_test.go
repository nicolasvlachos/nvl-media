package laravelmedia_test

import (
	"context"
	"fmt"
	laravel "go.laravel.com"
	"io"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	"go.laravel.com/laraveltest"
)

type deleteFailure struct {
	media.Store
	fail  bool
	calls int
}

func (s *deleteFailure) Delete(c context.Context, k string) error {
	s.calls++
	if s.fail {
		return io.ErrUnexpectedEOF
	}
	return s.Store.Delete(c, k)
}

func TestReconcileCommand(t *testing.T) {
	for _, state := range []media.ObjectState{media.ObjectStaging, media.ObjectGarbage, media.ObjectRemoved, media.ObjectProtected, media.ObjectLive} {
		for _, confirmed := range []bool{false, true} {
			for _, fail := range []bool{false, true} {
				if fail && (!confirmed || state == media.ObjectProtected || state == media.ObjectLive) {
					continue
				}
				t.Run(fmt.Sprintf("%s/confirmed-%t/fail-%t", state, confirmed, fail), func(t *testing.T) {
					repo := memory.New()
					d, e := storage.NewLocal(t.TempDir())
					if e != nil {
						t.Fatal(e)
					}
					defer d.Close()
					store := &deleteFailure{Store: d, fail: fail}
					worker := media.Actor{Type: "system", ID: "test"}
					now := time.Unix(1789000000, 0)
					svc, e := media.New(media.Config{Clock: func() time.Time { return now }, Repo: repo, WorkLease: time.Second,
						Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
							if a == worker && op == media.ReconcileAction {
								return nil
							}
							return media.ErrForbidden
						}),
						Owners:  media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return media.ErrForbidden }),
						Scanner: media.ScannerFunc(func(context.Context, io.Reader) error { return media.ErrForbidden }),
						Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
						Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxBytes: 100, MIMEs: []string{"application/pdf"}}}}})
					if e != nil {
						t.Fatal(e)
					}
					app := bridge.Configure(bridge.Options{Service: svc, WorkerActor: &worker})
					client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{app}})
					if e := repo.Update(client.Context(), func(tx media.WriteTx) error {
						return tx.InsertObject(media.ObjectRecord{Disk: "private", Key: "synthetic.pdf", State: state, NotBefore: now, WriteConfirmed: confirmed})
					}); e != nil {
						t.Fatal(e)
					}
					run := func() {
						client.Command("nvl:media:reconcile").AssertSuccessful().AssertOutputContains("examined 0 objects")
					}
					if !confirmed || state == media.ObjectProtected || state == media.ObjectLive {
						run()
						if store.calls != 0 {
							t.Fatal("unexpected delete")
						}
						return
					}
					expected := 1
					if fail {
						client.Command("nvl:media:reconcile").AssertFailed().AssertOutputContains("failed 1")
						store.fail = false
						now = now.Add(time.Second - time.Nanosecond)
						run()
						now = now.Add(time.Nanosecond)
						expected = 2
					}
					client.Command("nvl:media:reconcile").AssertSuccessful().AssertOutputContains("removed 1, failed 0")
					run()
					if store.calls != expected {
						t.Fatal("delete attempts", store.calls)
					}
					if e := repo.Read(client.Context(), func(tx media.ReadTx) error {
						v, e := tx.Object("private", "synthetic.pdf")
						if v.State != media.ObjectRemoved || v.Attempts != expected {
							t.Fatal(v.State, v.Attempts)
						}
						return e
					}); e != nil {
						t.Fatal(e)
					}
				})
			}
		}
	}
}
