package service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestAttachmentMutationsAreAuthorizedAndAtomic(t *testing.T) {
	var denyDetach media.AttachmentID
	var denyAttach media.AssetID
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, act media.Action, target media.Target) error {
		if a != actor {
			return media.ErrForbidden
		}
		if act == media.DetachAction && target.Attachment != nil && target.Attachment.ID == denyDetach {
			return media.ErrForbidden
		}
		if act == media.AttachAction && target.Asset != nil && target.Asset.ID == denyAttach {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) {
		slots := c.Slots["website"]
		slots[0].MaxFiles = 3
		extra := slots[0]
		extra.Name = "banner"
		c.Slots["website"] = append(slots, extra)
	})
	a, b, c := uploadLogo(t, s), uploadLogo(t, s), uploadLogo(t, s)
	first, second, third := attach(t, s, website, "logo", a.ID), attach(t, s, website, "logo", b.ID), attach(t, s, website, "banner", c.ID)
	denyAttach = c.ID
	if _, err := s.Sync(ctx, actor, website, "logo", []media.AttachInput{{AssetID: c.ID}}); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("denied sync: %v", err)
	}
	rows, err := s.ListSlot(ctx, actor, website, "logo")
	if err != nil || len(rows) != 2 {
		t.Fatalf("sync rollback failed: %+v %v", rows, err)
	}
	denyAttach = second.AssetID
	if err = s.Reorder(ctx, actor, website, "logo", []media.AttachmentID{first.ID, second.ID}); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("denied reorder: %v", err)
	}
	rows, err = s.ListSlot(ctx, actor, website, "logo")
	if err != nil || len(rows) != 2 || rows[0].Position != 0 || rows[1].Position != 0 {
		t.Fatalf("reorder rollback: %+v %v", rows, err)
	}
	denyAttach = ""
	denyDetach = third.ID
	if err = s.DetachOwner(ctx, actor, website); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("denied owner detach: %v", err)
	}
	rows, err = s.ListSlot(ctx, actor, website, "logo")
	if err != nil || len(rows) != 2 {
		t.Fatalf("owner detach rolled back incorrectly: %+v %v", rows, err)
	}
	denyDetach = ""
	if err = s.DetachOwner(ctx, actor, website); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []string{"logo", "banner"} {
		rows, err = s.ListSlot(ctx, actor, website, slot)
		if err != nil || len(rows) != 0 {
			t.Fatalf("owner detach left %s: %+v %v", slot, rows, err)
		}
	}
	if err = s.ClearSlot(ctx, actor, website, "logo"); err != nil {
		t.Fatal(err)
	}
	if err = s.DetachOwner(ctx, media.Actor{Type: "user", ID: "guest"}, website); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("empty owner authorization: %v", err)
	}
	if err = s.Reorder(ctx, actor, website, "logo", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.DetachOwner(ctx, actor, media.OwnerRef{Type: "invalid/path", ID: "x"}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("bad owner: %v", err)
	}
}

type signingStore struct {
	media.Store
	called bool
	key    string
	ttl    time.Duration
}

func (s *signingStore) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	s.called = true
	s.key = key
	s.ttl = ttl
	return "https://signed.example/object?fixture=1", nil
}
func TestProviderAndDirectURLAccess(t *testing.T) {
	var signed *signingStore
	canSign := true
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, act media.Action, _ media.Target) error {
		if a != actor || act == media.SignAction && !canSign {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) {
		d := c.Disks["public"]
		d.PublicBaseURL = "https://cdn.example/media"
		d.AllowProviderLinks = true
		d.MaximumTTL = time.Minute
		signed = &signingStore{Store: d.Store}
		d.Store = signed
		c.Disks["public"] = d
	})
	a := uploadLogo(t, s)
	u := attach(t, s, website, "logo", a.ID)
	req := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID}
	direct, err := s.DirectURL(ctx, actor, req)
	if err != nil || !strings.HasPrefix(direct, "https://cdn.example/media/library/logos/") {
		t.Fatalf("direct %q %v", direct, err)
	}
	link, err := s.ProviderURL(ctx, actor, req, 30*time.Second)
	if err != nil || !signed.called || signed.key != a.Key || signed.ttl != 30*time.Second || link != "https://signed.example/object?fixture=1" {
		t.Fatalf("signed provider %q %v", link, err)
	}
	for _, ttl := range []time.Duration{0, 2 * time.Minute} {
		if _, err = s.ProviderURL(ctx, actor, req, ttl); !errors.Is(err, media.ErrForbidden) {
			t.Fatalf("unsafe TTL: %v", err)
		}
	}
	canSign = false
	if _, err = s.ProviderURL(ctx, actor, req, time.Second); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("sign denied: %v", err)
	}
	doc := uploadPDF(t, s)
	p := attach(t, s, user, "documents", doc.ID)
	private := media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: p.ID}
	if _, err = s.DirectURL(ctx, actor, private); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("private direct URL: %v", err)
	}
	if _, err = s.ProviderURL(ctx, actor, private, time.Second); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("provider opt-in bypassed: %v", err)
	}
	if _, err = s.DirectURL(ctx, media.Actor{Type: "user", ID: "guest"}, req); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("direct unauthorized: %v", err)
	}
}
func TestSignedGrantTamperingAndExpiry(t *testing.T) {
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	u := attach(t, s, website, "logo", a.ID)
	secret := bytes.Repeat([]byte{7}, 32)
	for _, endpoint := range []string{"http://insecure.example/download", "//another.example/x", "/a/../x", "/x?secret=1"} {
		if _, err := media.NewLinkSigner(s, secret, endpoint, time.Minute); !errors.Is(err, media.ErrInvalid) {
			t.Fatalf("invalid endpoint %s: %v", endpoint, err)
		}
	}
	signer, err := media.NewLinkSigner(s, secret, "/download", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID}
	if _, err = signer.Issue(ctx, actor, req, 2*time.Minute); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("TTL: %v", err)
	}
	link, err := signer.Issue(ctx, actor, req, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	grant := parsed.Query().Get("grant")
	if _, err = signer.Open(ctx, "x"+grant); err == nil {
		t.Fatal("tampered grant accepted")
	}
	rotated, err := media.NewLinkSigner(s, bytes.Repeat([]byte{8}, 32), "/download", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rotated.Open(ctx, grant); err == nil {
		t.Fatal("old secret accepted")
	}
	now = now.Add(2 * time.Minute)
	if _, err = signer.Open(ctx, grant); err == nil {
		t.Fatal("expired grant accepted")
	}
}

func TestMultipartMultiplePartsAbortAndExpiry(t *testing.T) {
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.StagingDisk = "private"
		c.Clock = func() time.Time { return now }
		c.WorkLease = time.Second
		sl := c.Slots["user"]
		sl[0].MaxBytes = 1 << 20
		c.Slots["user"] = sl
	})
	data := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("x"), 70<<10)...)
	digest := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	begin := func() media.SessionInfo {
		v, err := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "multi.pdf", Size: int64(len(data)), PartSize: 64 << 10, SHA256: digest(data), TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := begin()
	if _, err := s.CompleteMultipart(ctx, actor, v.ID, nil); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("incomplete: %v", err)
	}
	if _, err := s.PutPart(ctx, actor, v.ID, 3, digest(data), bytes.NewReader(data)); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("invalid part: %v", err)
	}
	for _, part := range []int{2, 1} {
		start := (part - 1) * (64 << 10)
		end := min(part*(64<<10), len(data))
		b := data[start:end]
		if _, err := s.PutPart(ctx, actor, v.ID, part, digest(b), bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.CompleteMultipart(ctx, actor, v.ID, &media.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: out.Attachment.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(d.Body)
	d.Body.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("out-of-order chunks assembled incorrectly")
	}
	abort := begin()
	b := data[:64<<10]
	if _, err = s.PutPart(ctx, actor, abort.ID, 1, digest(b), bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	if err = s.AbortMultipart(ctx, actor, abort.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.AbortMultipart(ctx, actor, abort.ID); err != nil {
		t.Fatal(err)
	}
	expire := begin()
	if _, err = s.PutPart(ctx, actor, expire.ID, 1, digest(b), bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err = s.PutPart(ctx, actor, expire.ID, 2, digest(data[64<<10:]), bytes.NewReader(data[64<<10:])); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("expired session accepted: %v", err)
	}
	n, err := s.PruneMultipart(ctx, actor, 10)
	if err != nil || n != 1 {
		t.Fatalf("prune %d %v", n, err)
	}
	status, err := s.MultipartStatus(ctx, actor, expire.ID)
	if err != nil || status.State != media.UploadAborted {
		t.Fatalf("expiry status %+v %v", status, err)
	}
	report, err := s.Reconcile(ctx, actor, 20)
	if err != nil || report.Removed != 4 || report.Failed != 0 {
		t.Fatalf("retired chunks %+v %v", report, err)
	}
}
func TestDoctorAndReadOnlyPolicy(t *testing.T) {
	s, _, priv := setup(t, nil, nil)
	checks, err := s.Doctor(ctx, actor)
	if err != nil || len(checks) < 7 {
		t.Fatalf("doctor %+v %v", checks, err)
	}
	for _, check := range checks {
		if !check.Passed {
			t.Fatalf("unexpected unhealthy check: %+v", check)
		}
	}
	if _, err = s.Doctor(ctx, media.Actor{Type: "user", ID: "guest"}); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("unauthorized doctor: %v", err)
	}
	if err = priv.Close(); err != nil {
		t.Fatal(err)
	}
	checks, err = s.Doctor(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if check.Name == "storage.private" && !check.Passed {
			return
		}
	}
	t.Fatalf("closed root not reported: %+v", checks)
}

type collisionStore struct {
	media.Store
	failure error
	key     string
}

func (s *collisionStore) Put(ctx context.Context, key string, _ io.Reader, _ int64, mime string) error {
	s.key = key
	// A provider reports a preexisting object at the exclusively generated
	// key. Simulate it with independent fixture bytes.
	if err := s.Store.Put(ctx, key, strings.NewReader("preexisting"), 11, mime); err != nil {
		return err
	}
	return s.failure
}
func TestJournalProtectsExistingProviderObject(t *testing.T) {
	for _, failure := range []error{media.ErrObjectExists, media.ErrWriteConflict} {
		t.Run(failure.Error(), func(t *testing.T) { checkProtectedWrite(t, failure) })
	}
}
func checkProtectedWrite(t *testing.T, failure error) {
	now := time.Now()
	var store *collisionStore
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) {
		d := c.Disks["public"]
		store = &collisionStore{Store: d.Store, failure: failure}
		d.Store = store
		c.Disks["public"] = d
		c.Clock = func() time.Time { return now }
		c.StageTTL = time.Second
		c.WorkLease = time.Second
	})
	if _, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t)}, media.Placement{}); !errors.Is(err, failure) {
		t.Fatalf("collision was not rejected: %v", err)
	}
	now = now.Add(2 * time.Second)
	report, err := s.Reconcile(ctx, actor, 10)
	if err != nil || report.Examined != 0 {
		t.Fatalf("protected key swept %+v %v", report, err)
	}
	r, err := pub.Open(ctx, store.key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(b) != "preexisting" {
		t.Fatalf("preexisting bytes changed: %q %v", b, err)
	}
}

type corruptStore struct {
	media.Store
	key string
}

func (s *corruptStore) Put(ctx context.Context, key string, _ io.Reader, n int64, mime string) error {
	s.key = key
	return s.Store.Put(ctx, key, bytes.NewReader(make([]byte, n)), n, mime)
}
func TestJournalRejectsCorruptProviderWrite(t *testing.T) {
	now := time.Now()
	var store *corruptStore
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) {
		d := c.Disks["public"]
		store = &corruptStore{Store: d.Store}
		d.Store = store
		c.Disks["public"] = d
		c.Clock = func() time.Time { return now }
		c.StageTTL = time.Second
		c.WorkLease = time.Second
	})
	if _, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t)}, media.Placement{}); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("corrupt provider write accepted: %v", err)
	}
	page, err := s.Catalog(ctx, actor, "", 10)
	if err != nil || len(page.Assets) != 0 {
		t.Fatalf("corrupt bytes published %+v %v", page, err)
	}
	now = now.Add(2 * time.Second)
	report, err := s.Reconcile(ctx, actor, 10)
	if err != nil || report.Removed != 1 {
		t.Fatalf("corrupt stage not reconciled %+v %v", report, err)
	}
	if _, err = pub.Open(ctx, store.key); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("corrupt stage retained %v", err)
	}
}

type deletionStore struct {
	media.Store
	fail bool
}

func (s *deletionStore) Delete(ctx context.Context, key string) error {
	if s.fail {
		return errors.New("synthetic delete failure")
	}
	return s.Store.Delete(ctx, key)
}
func TestPurgeJobRetriesStorageFailure(t *testing.T) {
	now := time.Now()
	var store *deletionStore
	s, pub, _ := setup(t, nil, nil, func(c *media.Config) {
		d := c.Disks["public"]
		store = &deletionStore{Store: d.Store, fail: true}
		d.Store = store
		c.Disks["public"] = d
		c.Clock = func() time.Time { return now }
	})
	a := uploadLogo(t, s)
	if err := s.DeleteUnused(ctx, actor, a.ID); err != nil {
		t.Fatal(err)
	}
	result, err := s.RunNext(ctx, actor)
	if err != nil || result.Job.State != media.JobPending || result.Job.Kind != media.PurgeJob {
		t.Fatalf("failure marked complete %+v %v", result, err)
	}
	r, err := pub.Open(ctx, a.Key)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	store.fail = false
	now = now.Add(3 * time.Second)
	result, err = s.RunNext(ctx, actor)
	if err != nil || result.Job.State != media.JobSucceeded {
		t.Fatalf("purge retry %+v %v", result, err)
	}
	if _, err = pub.Open(ctx, a.Key); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("purged bytes remain: %v", err)
	}
}

func TestTypedIdentitiesAndLifecycle(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	if a.Lifecycle() != media.Available || !a.Origin.Valid() || a.Origin.MediaOwner() != a.Origin {
		t.Fatal("identity contract")
	}
	j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := media.ParseJobID(string(j.ID)); err != nil || id != j.ID {
		t.Fatalf("job id %q %v", id, err)
	}
	if _, err = media.ParseJobID("bad"); !errors.Is(err, media.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = media.ParseUploadID("bad"); !errors.Is(err, media.ErrInvalid) {
		t.Fatal(err)
	}
	id, err := media.ParseUploadID("00000000-0000-0000-0000-000000000001")
	if err != nil || !id.Valid() {
		t.Fatal(err)
	}
	a.Deleted = true
	if a.Lifecycle() != media.Deleted {
		t.Fatal("deleted lifecycle")
	}
}

// Host policy receives detached copies: a policy implementation must not
// mutate a published asset or association by editing Target data.
func TestAuthorizationTargetsCannotMutateCanonicalRecords(t *testing.T) {
	mutate := false
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, target media.Target) error {
		if a != actor {
			return media.ErrForbidden
		}
		if mutate {
			if target.Asset != nil {
				target.Asset.Presentation.Metadata["label"] = "tampered"
				if len(target.Asset.Definitions) > 0 {
					target.Asset.Definitions[0].Label = "tampered"
				}
				target.Asset.Origin = other
			}
			if target.Attachment != nil {
				target.Attachment.Metadata["label"] = "tampered"
				target.Attachment.Owner = other
			}
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil)
	out, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t), Presentation: media.Presentation{Metadata: map[string]string{"label": "asset"}}}, media.Placement{Metadata: map[string]string{"label": "attachment"}})
	if err != nil {
		t.Fatal(err)
	}
	mutate = true
	read, err := s.ListSlotMedia(ctx, actor, website, "logo")
	if err != nil || len(read) != 1 || read[0].Asset.Presentation.Metadata["label"] != "asset" || read[0].Attachment.Metadata["label"] != "attachment" || read[0].Attachment.Owner != website {
		t.Fatalf("policy mutated result %+v %v", read, err)
	}
	if _, err = s.Generate(ctx, actor, out.Asset.ID, "thumb", 1); err != nil {
		t.Fatalf("recipe mutated: %v", err)
	}
	mutate = false
	read, err = s.ListSlotMedia(ctx, actor, website, "logo")
	if err != nil || len(read) != 1 || read[0].Asset.Presentation.Metadata["label"] != "asset" || read[0].Attachment.Metadata["label"] != "attachment" {
		t.Fatalf("persisted policy mutation %+v %v", read, err)
	}
}
func TestPrivateAndAmbiguousDownloadScopes(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { slots := c.Slots["website"]; slots[0].MaxFiles = 2; c.Slots["website"] = slots })
	a := uploadLogo(t, s)
	first := attach(t, s, website, "logo", a.ID)
	second, err := s.Attach(ctx, actor, media.AttachInput{Owner: website, Slot: "logo", AssetID: a.ID, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID}); !errors.Is(err, media.ErrConflict) {
		t.Fatalf("ambiguous usage accepted %v", err)
	}
	for _, id := range []media.AttachmentID{first.ID, second.ID} {
		d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: id})
		if err != nil {
			t.Fatal(err)
		}
		d.Body.Close()
	}
	doc := uploadPDF(t, s)
	if _, err = s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AssetID: doc.ID}); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("unplaced private content exposed %v", err)
	}
	if _, err = s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: first.ID, AssetID: doc.ID}); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("conflicting IDs accepted %v", err)
	}
	if _, err = s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: first.ID, Label: "../thumb"}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("invalid label %v", err)
	}
}

type contendedVariationStore struct {
	media.Store
	attempted []string
	conflict  bool
}

func (s *contendedVariationStore) Put(c context.Context, key string, body io.Reader, n int64, mime string) error {
	if s.conflict {
		s.conflict = false
		s.attempted = append(s.attempted, key)
		if _, err := io.Copy(io.Discard, body); err != nil {
			return err
		}
		return media.ErrWriteConflict
	}
	if len(s.attempted) > 0 {
		s.attempted = append(s.attempted, key)
	}
	return s.Store.Put(c, key, body, n, mime)
}

func TestWorkerRetriesWriteConflictWithFreshStage(t *testing.T) {
	now := time.Now()
	var store *contendedVariationStore
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		d := c.Disks["public"]
		store = &contendedVariationStore{Store: d.Store}
		d.Store = store
		c.Disks["public"] = d
		c.Clock = func() time.Time { return now }
	})
	a := uploadLogo(t, s)
	j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	store.conflict = true
	r, err := s.RunNext(ctx, actor)
	if err != nil || r.Job.State != media.JobPending || r.Job.ID != j.ID || len(store.attempted) != 1 {
		t.Fatalf("first attempt %v %v", r.Job.State, err)
	}
	now = r.Job.RunAt
	r, err = s.RunNext(ctx, actor)
	if err != nil || r.Job.State != media.JobSucceeded || r.Job.ID != j.ID || len(store.attempted) != 2 || store.attempted[0] == store.attempted[1] {
		t.Fatalf("second attempt %v %v", r.Job.State, err)
	}
}
