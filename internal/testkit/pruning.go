package testkit

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type PruneFixture struct {
	*media.Service
	T      *testing.T
	Now    time.Time
	Denied map[media.Action]bool
	Pub    media.Store
	Priv   media.Store
}

func (f *PruneFixture) Must(e error) {
	f.T.Helper()
	if e != nil {
		f.T.Fatal(e)
	}
}

func (f *PruneFixture) Stored(s media.Store, key string) bool {
	f.T.Helper()
	r, e := s.Open(Ctx, key)
	if errors.Is(e, media.ErrNotFound) {
		return false
	}
	f.Must(e)
	f.Must(r.Close())
	return true
}

func (f *PruneFixture) Document(o media.OwnerRef, body string) media.Asset {
	f.T.Helper()
	u, e := f.UploadAndReplaceSingle(Ctx, Actor, media.UploadInput{Owner: o, Slot: "documents", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\n" + body)}, media.Placement{})
	f.Must(e)
	return u.Asset
}

// Settle runs every due job, then removes retired objects.
func (f *PruneFixture) Settle() {
	f.T.Helper()
	for {
		r, e := f.RunNext(Ctx, Actor)
		f.Must(e)
		if !r.Found {
			break
		}
		if r.Job.State != media.JobSucceeded {
			f.T.Fatal(r.Job.State, r.Job.FailureCode)
		}
	}
	r, e := f.Reconcile(Ctx, Actor, 100)
	f.Must(e)
	if r.Failed != 0 {
		f.T.Fatal(r)
	}
}
