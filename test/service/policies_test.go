package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

var worker = media.Actor{Type: "system", ID: "worker"}

func TestAllowSignedIn(t *testing.T) {
	auth := media.AllowSignedIn(worker)
	for _, op := range []media.Action{media.UploadAction, media.AttachAction, media.ReuseAction, media.DetachAction, media.ViewAction, media.CatalogAction,
		media.LibraryAction, media.DownloadAction, media.UsagesAction, media.DeleteAction, media.ConvertAction, media.MetadataAction, media.ReplaceAction,
		media.RelocateAction, media.PublishAction, media.SignAction, media.MultipartAction, media.ImportAction} {
		target := media.Target{Owner: website}
		if op == media.CatalogAction {
			target = media.Target{}
		}
		if e := auth.Authorize(ctx, actor, op, target); e != nil {
			t.Error("user", op, e)
		}
	}
	for _, op := range []media.Action{media.WorkerAction, media.ReconcileAction, media.PurgeAction, "future"} {
		if e := auth.Authorize(ctx, actor, op, media.Target{Owner: website}); !errors.Is(e, media.ErrForbidden) {
			t.Error("user", op, e)
		}
	}
	for _, op := range []media.Action{media.WorkerAction, media.ReconcileAction, media.PurgeAction, media.ConvertAction, media.MultipartAction, media.DeleteAction} {
		if e := auth.Authorize(ctx, worker, op, media.Target{}); e != nil {
			t.Error("worker", op, e)
		}
	}
	for _, op := range []media.Action{media.UploadAction, media.DownloadAction, media.ViewAction, media.SignAction, media.PublishAction, media.ImportAction, "future"} {
		if e := auth.Authorize(ctx, worker, op, media.Target{Owner: website}); !errors.Is(e, media.ErrForbidden) {
			t.Error("worker", op, e)
		}
	}
	if e := auth.Authorize(ctx, media.Actor{}, media.ViewAction, media.Target{Owner: website}); !errors.Is(e, media.ErrForbidden) {
		t.Error("anonymous", e)
	}
}

func TestAllowOwners(t *testing.T) {
	failure := errors.New("database unavailable")
	auth := media.AllowOwners(func(_ context.Context, a media.Actor, o media.OwnerRef) error {
		if a.ID == "broken" {
			return failure
		}
		if o == website || a.ID == "both" && o == invoice {
			return nil
		}
		return media.ErrForbidden
	}, worker)
	logo := &media.Asset{Origin: website}
	foreign := &media.Asset{Origin: invoice}
	both, broken := media.Actor{Type: "user", ID: "both"}, media.Actor{Type: "user", ID: "broken"}
	for _, c := range []struct {
		name   string
		actor  media.Actor
		op     media.Action
		target media.Target
		want   error
	}{
		{"own upload", actor, media.UploadAction, media.Target{Owner: website}, nil},
		{"other upload", actor, media.UploadAction, media.Target{Owner: invoice}, media.ErrForbidden},
		{"own edit", actor, media.MetadataAction, media.Target{Owner: website, Asset: logo}, nil},
		{"view placed foreign asset", actor, media.ViewAction, media.Target{Owner: website, Asset: foreign}, nil},
		{"detach foreign asset", actor, media.DetachAction, media.Target{Owner: website, Asset: foreign}, nil},
		{"reuse foreign asset", actor, media.ReuseAction, media.Target{Owner: website, Asset: foreign}, media.ErrForbidden},
		{"reuse with both grants", both, media.ReuseAction, media.Target{Owner: website, Asset: foreign}, nil},
		{"global catalog", actor, media.CatalogAction, media.Target{}, media.ErrForbidden},
		{"worker role", actor, media.WorkerAction, media.Target{}, media.ErrForbidden},
		{"worker", worker, media.WorkerAction, media.Target{}, nil},
		{"policy failure", broken, media.ViewAction, media.Target{Owner: website}, failure},
	} {
		if e := auth.Authorize(ctx, c.actor, c.op, c.target); !errors.Is(e, c.want) {
			t.Error(c.name, e)
		}
	}
	if media.AllowOwners(nil).Authorize(ctx, actor, media.ViewAction, media.Target{Owner: website}) == nil {
		t.Error("missing callback allowed access")
	}
}

func TestSimpleConfiguration(t *testing.T) {
	s, _, _ := setup(t, media.AllowSignedIn(worker), media.NoScanning(), func(c *media.Config) { c.Owners = media.AnyOwner() })
	anyone := media.OwnerRef{Type: "website", ID: "another"}
	u, e := s.For(anyone).Slot("logo").Upload(ctx, actor, "logo.png", picture(t))
	if e != nil || u.Attachment.ID == "" {
		t.Fatal(e)
	}
	if _, e = s.For(media.OwnerRef{Type: "unknown", ID: "x"}).Slot("logo").List(ctx, actor); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
	checks, e := s.Doctor(ctx, worker)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range checks {
		if c.Name == "scanner" {
			if !c.Passed || c.Detail != "virus scanning is turned off" {
				t.Fatal(c)
			}
			return
		}
	}
	t.Fatal("scanner choice missing from Doctor")
}
