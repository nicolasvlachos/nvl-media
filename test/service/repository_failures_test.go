package service_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

var errTraceUnavailable = errors.New("temporary repository failure")

type tracedRepo struct {
	media.Repository
	trace  []string
	index  int
	active bool
	fired  bool
}

func (r *tracedRepo) check(label string) bool {
	if !r.active {
		return false
	}
	r.trace = append(r.trace, label)
	if len(r.trace) == r.index {
		r.fired = true
		return true
	}
	return false
}

type tracedRead struct {
	media.ReadTx
	r *tracedRepo
}

type tracedWrite struct {
	media.WriteTx
	r *tracedRepo
}

func (r *tracedRepo) Read(c context.Context, f func(media.ReadTx) error) error {
	if r.check("Read") {
		return errTraceUnavailable
	}
	return r.Repository.Read(c, func(tx media.ReadTx) error { return f(tracedRead{tx, r}) })
}

func (r *tracedRepo) Update(c context.Context, f func(media.WriteTx) error) error {
	if r.check("Update") {
		return errTraceUnavailable
	}
	return r.Repository.Update(c, func(tx media.WriteTx) error {
		if e := f(tracedWrite{tx, r}); e != nil {
			return e
		}
		if r.check("BeforeCommit") {
			return errTraceUnavailable
		}
		return nil
	})
}

func (tx tracedRead) Asset(v0 media.AssetID) (media.Asset, error) {
	if tx.r.check("Asset") {
		var zero media.Asset
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Asset(v0)
}

func (tx tracedRead) Revision(v0 media.AssetID, v1 media.Revision) (media.Asset, error) {
	if tx.r.check("Revision") {
		var zero media.Asset
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Revision(v0, v1)
}

func (tx tracedRead) Revisions(v0 media.AssetID) ([]media.Asset, error) {
	if tx.r.check("Revisions") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Revisions(v0)
}

func (tx tracedRead) Attachment(v0 media.AttachmentID) (media.Attachment, error) {
	if tx.r.check("Attachment") {
		var zero media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Attachment(v0)
}

func (tx tracedRead) OwnerAttachments(v0 media.OwnerRef) ([]media.Attachment, error) {
	if tx.r.check("OwnerAttachments") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.OwnerAttachments(v0)
}

func (tx tracedRead) DigestCandidates(v0 string, v1 string, v2 int) ([]media.Asset, error) {
	if tx.r.check("DigestCandidates") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.DigestCandidates(v0, v1, v2)
}

func (tx tracedRead) Object(v0 string, v1 string) (media.ObjectRecord, error) {
	if tx.r.check("Object") {
		var zero media.ObjectRecord
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Object(v0, v1)
}

func (tx tracedRead) DueObjects(v0 time.Time, v1 int) ([]media.ObjectRecord, error) {
	if tx.r.check("DueObjects") {
		var zero []media.ObjectRecord
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.DueObjects(v0, v1)
}

func (tx tracedRead) Job(v0 media.JobID) (media.Job, error) {
	if tx.r.check("Job") {
		var zero media.Job
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Job(v0)
}

func (tx tracedRead) DueJobs(v0 time.Time, v1 int) ([]media.Job, error) {
	if tx.r.check("DueJobs") {
		var zero []media.Job
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.DueJobs(v0, v1)
}

func (tx tracedRead) UploadSession(v0 media.UploadID) (media.UploadSession, error) {
	if tx.r.check("UploadSession") {
		var zero media.UploadSession
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.UploadSession(v0)
}

func (tx tracedRead) DueUploads(v0 time.Time, v1 int) ([]media.UploadSession, error) {
	if tx.r.check("DueUploads") {
		var zero []media.UploadSession
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.DueUploads(v0, v1)
}

func (tx tracedRead) Library(origins []media.OwnerRef, f media.LibraryFilter, cursor *media.LibraryPosition) (media.LibraryRows, error) {
	if tx.r.check("Library") {
		return media.LibraryRows{}, errTraceUnavailable
	}
	return tx.ReadTx.(media.LibraryReader).Library(origins, f, cursor)
}

func (tx tracedRead) Catalog(v0 media.AssetID, v1 int) ([]media.Asset, error) {
	if tx.r.check("Catalog") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Catalog(v0, v1)
}

func (tx tracedRead) Usages(v0 media.AssetID) ([]media.Attachment, error) {
	if tx.r.check("Usages") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Usages(v0)
}

func (tx tracedRead) HasPin(v0 media.AssetID, v1 media.Revision) (bool, error) {
	if tx.r.check("HasPin") {
		var zero bool
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.HasPin(v0, v1)
}

func (tx tracedRead) Slot(v0 media.OwnerRef, v1 string) ([]media.Attachment, error) {
	if tx.r.check("Slot") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Slot(v0, v1)
}

func (tx tracedRead) SlotSources(v0 media.OwnerRef, v1 string, v2 bool) (media.SlotSources, error) {
	if tx.r.check("SlotSources") {
		var zero media.SlotSources
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.SlotSources(v0, v1, v2)
}

func (tx tracedRead) Variations(v0 media.AssetID) ([]media.Variation, error) {
	if tx.r.check("Variations") {
		var zero []media.Variation
		return zero, errTraceUnavailable
	}
	return tx.ReadTx.Variations(v0)
}

func (tx tracedWrite) Asset(v0 media.AssetID) (media.Asset, error) {
	if tx.r.check("Asset") {
		var zero media.Asset
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Asset(v0)
}

func (tx tracedWrite) Revision(v0 media.AssetID, v1 media.Revision) (media.Asset, error) {
	if tx.r.check("Revision") {
		var zero media.Asset
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Revision(v0, v1)
}

func (tx tracedWrite) Revisions(v0 media.AssetID) ([]media.Asset, error) {
	if tx.r.check("Revisions") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Revisions(v0)
}

func (tx tracedWrite) Attachment(v0 media.AttachmentID) (media.Attachment, error) {
	if tx.r.check("Attachment") {
		var zero media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Attachment(v0)
}

func (tx tracedWrite) OwnerAttachments(v0 media.OwnerRef) ([]media.Attachment, error) {
	if tx.r.check("OwnerAttachments") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.OwnerAttachments(v0)
}

func (tx tracedWrite) DigestCandidates(v0 string, v1 string, v2 int) ([]media.Asset, error) {
	if tx.r.check("DigestCandidates") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.DigestCandidates(v0, v1, v2)
}

func (tx tracedWrite) Object(v0 string, v1 string) (media.ObjectRecord, error) {
	if tx.r.check("Object") {
		var zero media.ObjectRecord
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Object(v0, v1)
}

func (tx tracedWrite) DueObjects(v0 time.Time, v1 int) ([]media.ObjectRecord, error) {
	if tx.r.check("DueObjects") {
		var zero []media.ObjectRecord
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.DueObjects(v0, v1)
}

func (tx tracedWrite) Job(v0 media.JobID) (media.Job, error) {
	if tx.r.check("Job") {
		var zero media.Job
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Job(v0)
}

func (tx tracedWrite) DueJobs(v0 time.Time, v1 int) ([]media.Job, error) {
	if tx.r.check("DueJobs") {
		var zero []media.Job
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.DueJobs(v0, v1)
}

func (tx tracedWrite) UploadSession(v0 media.UploadID) (media.UploadSession, error) {
	if tx.r.check("UploadSession") {
		var zero media.UploadSession
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.UploadSession(v0)
}

func (tx tracedWrite) DueUploads(v0 time.Time, v1 int) ([]media.UploadSession, error) {
	if tx.r.check("DueUploads") {
		var zero []media.UploadSession
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.DueUploads(v0, v1)
}

func (tx tracedWrite) Catalog(v0 media.AssetID, v1 int) ([]media.Asset, error) {
	if tx.r.check("Catalog") {
		var zero []media.Asset
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Catalog(v0, v1)
}

func (tx tracedWrite) Usages(v0 media.AssetID) ([]media.Attachment, error) {
	if tx.r.check("Usages") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Usages(v0)
}

func (tx tracedWrite) HasPin(v0 media.AssetID, v1 media.Revision) (bool, error) {
	if tx.r.check("HasPin") {
		var zero bool
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.HasPin(v0, v1)
}

func (tx tracedWrite) Slot(v0 media.OwnerRef, v1 string) ([]media.Attachment, error) {
	if tx.r.check("Slot") {
		var zero []media.Attachment
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Slot(v0, v1)
}

func (tx tracedWrite) SlotSources(v0 media.OwnerRef, v1 string, v2 bool) (media.SlotSources, error) {
	if tx.r.check("SlotSources") {
		var zero media.SlotSources
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.SlotSources(v0, v1, v2)
}

func (tx tracedWrite) Variations(v0 media.AssetID) ([]media.Variation, error) {
	if tx.r.check("Variations") {
		var zero []media.Variation
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.Variations(v0)
}

func (tx tracedWrite) InsertAsset(v0 media.Asset) error {
	if tx.r.check("InsertAsset") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertAsset(v0)
}

func (tx tracedWrite) SaveAsset(v0 media.Asset) error {
	if tx.r.check("SaveAsset") {
		return errTraceUnavailable
	}
	return tx.WriteTx.SaveAsset(v0)
}

func (tx tracedWrite) InsertRevision(v0 media.Asset) error {
	if tx.r.check("InsertRevision") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertRevision(v0)
}

func (tx tracedWrite) SaveAttachment(v0 media.Attachment) error {
	if tx.r.check("SaveAttachment") {
		return errTraceUnavailable
	}
	return tx.WriteTx.SaveAttachment(v0)
}

func (tx tracedWrite) InsertObject(v0 media.ObjectRecord) error {
	if tx.r.check("InsertObject") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertObject(v0)
}

func (tx tracedWrite) SaveObject(v0 media.ObjectRecord) error {
	if tx.r.check("SaveObject") {
		return errTraceUnavailable
	}
	return tx.WriteTx.SaveObject(v0)
}

func (tx tracedWrite) HasPendingConversion(v0 media.AssetID, v1 media.Revision, v2 string) (bool, error) {
	if tx.r.check("HasPendingConversion") {
		var zero bool
		return zero, errTraceUnavailable
	}
	return tx.WriteTx.HasPendingConversion(v0, v1, v2)
}

func (tx tracedWrite) InsertJob(v0 media.Job) error {
	if tx.r.check("InsertJob") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertJob(v0)
}

func (tx tracedWrite) SaveJob(v0 media.Job) error {
	if tx.r.check("SaveJob") {
		return errTraceUnavailable
	}
	return tx.WriteTx.SaveJob(v0)
}

func (tx tracedWrite) InsertUploadSession(v0 media.UploadSession) error {
	if tx.r.check("InsertUploadSession") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertUploadSession(v0)
}

func (tx tracedWrite) SaveUploadSession(v0 media.UploadSession) error {
	if tx.r.check("SaveUploadSession") {
		return errTraceUnavailable
	}
	return tx.WriteTx.SaveUploadSession(v0)
}

func (tx tracedWrite) Tombstone(v0 media.AssetID) error {
	if tx.r.check("Tombstone") {
		return errTraceUnavailable
	}
	return tx.WriteTx.Tombstone(v0)
}

func (tx tracedWrite) InsertAttachment(v0 media.Attachment) error {
	if tx.r.check("InsertAttachment") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertAttachment(v0)
}

func (tx tracedWrite) DeleteAttachment(v0 media.AttachmentID) error {
	if tx.r.check("DeleteAttachment") {
		return errTraceUnavailable
	}
	return tx.WriteTx.DeleteAttachment(v0)
}

func (tx tracedWrite) InsertVariation(v0 media.Variation) error {
	if tx.r.check("InsertVariation") {
		return errTraceUnavailable
	}
	return tx.WriteTx.InsertVariation(v0)
}

func (tx tracedRead) UnusedAssets(o media.OwnerRef, before time.Time, library bool, after media.AssetID, n int) ([]media.Asset, error) {
	if tx.r.check("UnusedAssets") {
		return nil, errTraceUnavailable
	}
	return tx.ReadTx.(media.MaintenanceReader).UnusedAssets(o, before, library, after, n)
}

func (tx tracedRead) SupersededAssets(o media.OwnerRef, before time.Time, after media.AssetID, n int) ([]media.Asset, error) {
	if tx.r.check("SupersededAssets") {
		return nil, errTraceUnavailable
	}
	return tx.ReadTx.(media.MaintenanceReader).SupersededAssets(o, before, after, n)
}

func (tx tracedRead) SlotAssets(kind, slot string, after media.AssetID, n int) ([]media.Asset, error) {
	if tx.r.check("SlotAssets") {
		return nil, errTraceUnavailable
	}
	return tx.ReadTx.(media.ConversionReader).SlotAssets(kind, slot, after, n)
}

func exerciseOperation(t *testing.T, op string, index int) ([]string, error) {
	r := &tracedRepo{index: index}
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return now }
		c.Fetcher = &remote{Name: "logo.png", Body: picture(t).String()}
		r.Repository = c.Repo
		c.Repo = r
		c.StagingDisk = "private"
		d := c.Disks["public"]
		d.AllowAnonymousRead = true
		d.PublicBaseURL = "https://cdn.example/media"
		d.AllowProviderLinks = true
		d.Store = &signingStore{Store: d.Store}
		c.Disks["public"] = d
	})
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	var a media.Asset
	var u media.Attachment
	switch op {
	case "SlotHandle.Upload", "Service.Upload", "Service.UploadAndAttach", "Service.DescribeSlot", "Service.Doctor", "Service.BeginMultipart", "Service.Reconcile":
	case "SlotHandle.Attach", "Service.Attach", "Service.DeleteUnused", "Service.Relocate", "Service.PurgeDeleted", "Service.Generate", "Service.RetryJob", "Service.RunNext", "Service.ReadJob", "Service.QueueConversion", "Service.UnusedAssets", "Service.PruneUnused", "Service.RebuildConversions":
		a = uploadLogo(t, s)
	default:
		a = uploadLogo(t, s)
		u = attach(t, s, website, "logo", a.ID)
	}
	if op == "Service.RebuildConversions" {
		_, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
		must(e)
	}
	if op == "Service.PurgeDeleted" {
		_, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
		must(e)
		must(s.DeleteUnused(ctx, actor, a.ID))
	}
	var job media.Job
	switch op {
	case "SlotHandle.Conversion", "Service.RetryJob", "Service.RunNext", "Service.ReadJob":
		var e error
		job, e = s.QueueConversion(ctx, actor, a.ID, "thumb")
		must(e)
		if op == "Service.RetryJob" {
			job.State = media.JobFailed
			must(r.Update(ctx, func(tx media.WriteTx) error { return tx.SaveJob(job) }))
		}
	}
	var id media.UploadID
	var body, digest string
	switch op {
	case "Service.PutPart":
		var sess media.SessionInfo
		sess, body, digest = newPDFSession(t, s)
		id = sess.ID
	case "Service.CompleteMultipart", "Service.QueueMultipartCompletion", "Service.AbortMultipart", "Service.MultipartStatus", "Service.PruneMultipart":
		id = stageDocument(t, s)
		if op == "Service.PruneMultipart" {
			now = now.Add(2 * time.Hour)
		}
	}
	if op == "Service.PruneRevisions" {
		_, e := s.Generate(ctx, actor, a.ID, "thumb", 1)
		must(e)
		_, e = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, Body: picture(t), Filename: "new.png", ExpectedRevision: 1})
		must(e)
	}
	unused := media.UnusedFilter{Before: now.Add(time.Second), IncludeLibrary: true}
	req := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID}
	var signer *media.LinkSigner
	var grant string
	if strings.HasPrefix(op, "LinkSigner.") {
		var e error
		signer, e = media.NewLinkSigner(s, make([]byte, 32), "/signed", time.Minute)
		must(e)
		if op == "LinkSigner.Open" {
			v, e := signer.Issue(ctx, actor, req, time.Minute)
			must(e)
			parsed, e := url.Parse(v)
			must(e)
			grant = parsed.Query().Get("grant")
		}
	}
	if op == "Service.ReplaceSingle" || op == "Service.Sync" {
		a = uploadLogo(t, s)
	}
	input := media.AttachInput{Owner: website, Slot: "logo", AssetID: a.ID}
	source := media.UploadInput{Owner: website, Slot: "logo", Body: picture(t), Filename: "logo.png"}
	var err error
	slot := s.For(website).Slot("logo")
	r.active = true
	switch op {
	case "Service.For", "OwnerHandle.Slot", "SlotHandle.Describe":
		_, err = s.For(website).Slot("logo").Describe(ctx, actor)
	case "SlotHandle.Upload":
		_, err = slot.Upload(ctx, actor, "file.png", picture(t))
	case "SlotHandle.Replace":
		_, err = slot.Replace(ctx, actor, "replacement.png", picture(t))
	case "SlotHandle.Attach":
		_, err = slot.Attach(ctx, actor, a.ID, media.Placement{})
	case "SlotHandle.List":
		_, err = slot.List(ctx, actor)
	case "SlotHandle.Detach":
		err = slot.Detach(ctx, actor, u.ID)
	case "SlotHandle.Conversion":
		_, err = slot.Conversion(ctx, actor, u.ID, job.ID)
	case "SlotHandle.Open":
		v, e := slot.Open(ctx, actor, u.ID, "")
		if e == nil {
			must(v.Body.Close())
		}
		err = e
	case "Service.SearchLibrary":
		_, err = s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, media.LibraryFilter{})
	case "LinkSigner.BoundTo":
		if !signer.BoundTo(s) || signer.BoundTo(nil) {
			t.Fatal("binding")
		}
	case "LinkSigner.Issue":
		_, err = signer.Issue(ctx, actor, req, time.Minute)
	case "LinkSigner.Open":
		var d media.Download
		d, err = signer.Open(ctx, grant)
		if err == nil {
			must(d.Body.Close())
		}
	case "Service.AbortMultipart":
		err = s.AbortMultipart(ctx, actor, id)
	case "Service.Attach":
		_, err = s.Attach(ctx, actor, input)
	case "Service.BeginMultipart":
		_, err = s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "t.pdf", Size: 16, PartSize: 64 << 10, SHA256: strings.Repeat("a", 64), TTL: time.Hour})
	case "Service.Catalog":
		_, err = s.Catalog(ctx, actor, "", 5)
	case "Service.ClearSlot":
		err = s.ClearSlot(ctx, actor, website, "logo")
	case "Service.CompleteMultipart":
		result, e := s.CompleteMultipart(ctx, actor, id, &media.Placement{})
		r.active = false
		status, check := s.MultipartStatus(ctx, actor, id)
		must(check)
		if e == nil {
			if status.State != media.UploadFinished || !result.Asset.ID.Valid() || status.Result != result.Asset.ID {
				t.Fatal("missing durable completion")
			}
			replay, check := s.CompleteMultipart(ctx, actor, id, &media.Placement{})
			must(check)
			if replay.Asset.ID != result.Asset.ID || replay.Attachment.ID != result.Attachment.ID {
				t.Fatal("replay changed result")
			}
		} else if status.State == media.UploadFinished {
			t.Fatal("unexpected completion")
		}
		err = e
	case "Service.Copy":
		_, err = s.Copy(ctx, actor, req, media.UploadInput{Owner: invoice, Slot: "logo"}, &media.Placement{})
	case "Service.DeleteUnused":
		err = s.DeleteUnused(ctx, actor, a.ID)
	case "Service.DescribeSlot":
		_, err = s.DescribeSlot(ctx, actor, website, "logo")
	case "Service.Detach":
		err = s.Detach(ctx, actor, website, "logo", u.ID)
	case "Service.DetachOwner":
		err = s.DetachOwner(ctx, actor, website)
	case "Service.DirectURL":
		_, err = s.DirectURL(ctx, actor, req)
	case "Service.Doctor":
		var checks []media.Check
		checks, err = s.Doctor(ctx, actor)
		for _, v := range checks {
			if v.Name == "repository" && !v.Passed {
				err = errTraceUnavailable
			}
		}
	case "Service.Generate":
		_, err = s.Generate(ctx, actor, a.ID, "thumb", 1)
	case "Service.ListSlot":
		_, err = s.ListSlot(ctx, actor, website, "logo")
	case "Service.ListSlotMedia":
		_, err = s.ListSlotMedia(ctx, actor, website, "logo")
	case "Service.MultipartStatus":
		_, err = s.MultipartStatus(ctx, actor, id)
	case "Service.Open":
		v, _, e := s.Open(ctx, actor, website, "logo", a.ID, "")
		if e == nil {
			must(v.Close())
		}
		err = e
	case "Service.OpenDownload":
		v, e := s.OpenDownload(ctx, actor, req)
		if e == nil {
			must(v.Body.Close())
		}
		err = e
	case "Service.OpenPublicDownload":
		v, e := s.OpenPublicDownload(ctx, req)
		if e == nil {
			must(v.Body.Close())
		}
		err = e
	case "Service.ProviderURL":
		_, err = s.ProviderURL(ctx, actor, req, time.Minute)
	case "Service.PruneMultipart":
		_, err = s.PruneMultipart(ctx, actor, 5)
	case "Service.PruneRevisions":
		var report media.PruneReport
		report, err = s.PruneRevisions(ctx, actor, media.RevisionFilter{Before: unused.Before})
		if err == nil && report.Pruned != 1 {
			t.Fatal(report)
		}
	case "Service.PruneUnused":
		var report media.PruneReport
		report, err = s.PruneUnused(ctx, actor, unused)
		if err == nil && report.Pruned != 1 {
			t.Fatal(report)
		}
	case "Service.RebuildConversions":
		var report media.RebuildReport
		report, err = s.RebuildConversions(ctx, actor, media.RebuildFilter{Force: true})
		if err == nil && report.Queued != 1 {
			t.Fatal(report)
		}
	case "Service.Import":
		_, err = s.Import(ctx, actor, media.ImportInput{URL: "https://example.com/logo.png", Upload: media.UploadInput{Owner: website, Slot: "logo"}})
	case "SlotHandle.Import":
		_, err = s.For(invoice).Slot("logo").Import(ctx, actor, "https://example.com/logo.png")
	case "SlotHandle.URL":
		_, err = s.For(website).Slot("logo").URL(ctx, actor, "", func(context.Context, media.Actor, media.DownloadRequest) (string, error) { return "/a", nil })
	case "Service.PurgeDeleted":
		err = s.PurgeDeleted(ctx, actor, a.ID)
	case "Service.PutPart":
		_, err = s.PutPart(ctx, actor, id, 1, digest, strings.NewReader(body))
	case "Service.QueueConversion":
		_, err = s.QueueConversion(ctx, actor, a.ID, "thumb")
	case "Service.QueueMultipartCompletion":
		_, err = s.QueueMultipartCompletion(ctx, actor, id, media.Placement{})
	case "Service.ReadAsset":
		_, err = s.ReadAsset(ctx, actor, a.ID)
	case "Service.ReadJob":
		_, err = s.ReadJob(ctx, actor, job.ID)
	case "Service.Reconcile":
		_, err = s.Reconcile(ctx, actor, 5)
	case "Service.Relocate":
		_, err = s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, Owner: invoice, Slot: "logo", ExpectedRevision: 1})
	case "Service.Reorder":
		err = s.Reorder(ctx, actor, website, "logo", []media.AttachmentID{u.ID})
	case "Service.ReplaceSingle":
		_, err = s.ReplaceSingle(ctx, actor, input)
	case "Service.ReplaceSource":
		_, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, Body: picture(t), Filename: "new.png", ExpectedRevision: 1})
	case "Service.RetryJob":
		_, err = s.RetryJob(ctx, actor, job.ID)
	case "Service.RunNext":
		var w media.WorkerResult
		w, err = s.RunNext(ctx, actor)
		if err == nil {
			if !w.Found {
				t.Fatal("missing job")
			}
			if w.Job.State == media.JobPending && w.Job.FailureCode == "retryable_failure" {
				err = errTraceUnavailable
			} else if w.Job.State != media.JobSucceeded {
				t.Fatal(w.Job.State)
			}
		}
	case "Service.Sync":
		_, err = s.Sync(ctx, actor, website, "logo", []media.AttachInput{input})
	case "Service.UnusedAssets":
		var page media.UnusedPage
		page, err = s.UnusedAssets(ctx, actor, unused)
		if err == nil && len(page.Assets) != 1 {
			t.Fatal(page)
		}
	case "Service.UpdateMetadata":
		name := "renamed.png"
		_, err = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name})
	case "Service.Upload":
		_, err = s.Upload(ctx, actor, source)
	case "Service.UploadAndAttach":
		_, err = s.UploadAndAttach(ctx, actor, source, media.Placement{})
	case "Service.UploadAndReplaceSingle":
		_, err = s.UploadAndReplaceSingle(ctx, actor, source, media.Placement{})
	case "Service.Usages":
		_, err = s.Usages(ctx, actor, a.ID)
	default:
		t.Fatal("unknown method")
	}
	r.active = false
	if index != 0 && !r.fired {
		t.Fatal("missed injection")
	}
	return r.trace, err
}

// One clean control per public method, then a fresh fixture per repository
// call along its successful trace. Doctor and RunNext report via state.
func TestRepositoryFailures(t *testing.T) {
	// Discover the exported surface so newly added methods require a control.
	var operations []string
	for _, receiver := range []reflect.Type{reflect.TypeFor[*media.LinkSigner](), reflect.TypeFor[*media.Service](), reflect.TypeFor[*media.OwnerHandle](), reflect.TypeFor[*media.SlotHandle]()} {
		for i := 0; i < receiver.NumMethod(); i++ {
			operations = append(operations, receiver.Elem().Name()+"."+receiver.Method(i).Name)
		}
	}
	for _, op := range operations {
		t.Run(op, func(t *testing.T) {
			calls, err := exerciseOperation(t, op, 0)
			t.Run("control", func(t *testing.T) {
				if err != nil {
					t.Fatal(err)
				}
			})
			if err != nil {
				t.Fatal("control failed", err)
			}
			for i, call := range calls {
				t.Run(fmt.Sprintf("%02d-%s", i+1, call), func(t *testing.T) {
					got, err := exerciseOperation(t, op, i+1)
					if len(got) <= i || got[i] != call {
						t.Fatal("changed trace", got, call)
					}
					// The last transaction only releases an already completed claim.
					if op == "Service.CompleteMultipart" && i >= len(calls)-3 {
						if strings.Join(calls[len(calls)-3:], "/") != "Update/UploadSession/BeforeCommit" || err != nil {
							t.Fatal("cleanup changed the outcome", err)
						}
					} else if err == nil {
						t.Error("silent success after repository failure", call)
					}
				})
			}
		})
	}
}
