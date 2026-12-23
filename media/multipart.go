package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"sort"
	"time"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

type BeginUpload struct {
	Owner          OwnerRef
	Slot, Filename string
	Size, PartSize int64
	SHA256         string
	TTL            time.Duration
}

type SessionInfo struct {
	ID             UploadID
	Size, PartSize int64
	Received       []int
	ExpiresAt      time.Time
	State          UploadState
	Result         AssetID
}

func sessionInfo(v UploadSession) SessionInfo {
	out := SessionInfo{ID: v.ID, Size: v.Size, PartSize: v.PartSize, ExpiresAt: v.ExpiresAt.UTC(), State: v.State, Result: v.Result}
	for _, p := range v.Parts {
		out.Received = append(out.Received, p.Number)
	}
	sort.Ints(out.Received)
	return out
}

// BeginMultipart creates a persisted, application-proxied resumable upload.
// Unscanned chunks can only be written into a dedicated private staging disk.
func (s *Service) BeginMultipart(ctx context.Context, actor Actor, in BeginUpload) (SessionInfo, error) {
	if s.stagingDisk == "" {
		return SessionInfo{}, ErrForbidden
	}
	sl, e := s.owner(ctx, in.Owner, in.Slot)
	if e != nil {
		return SessionInfo{}, e
	}
	if e = s.allow(ctx, actor, MultipartAction, Target{Owner: in.Owner, Slot: in.Slot}); e != nil {
		return SessionInfo{}, e
	}
	if e = s.allow(ctx, actor, UploadAction, Target{Owner: in.Owner, Slot: in.Slot}); e != nil {
		return SessionInfo{}, e
	}
	if !filetype.ValidFilename(in.Filename) || !validDigest(in.SHA256) || in.Size < 1 || in.Size > sl.MaxBytes || in.PartSize < 64<<10 || in.PartSize > 16<<20 || in.TTL < time.Minute || in.TTL > 24*time.Hour || (in.Size+in.PartSize-1)/in.PartSize > 10000 {
		return SessionInfo{}, ErrInvalid
	}
	id, e := uuid()
	if e != nil {
		return SessionInfo{}, e
	}
	v := UploadSession{ID: UploadID(id), Actor: actor, Owner: in.Owner, Slot: in.Slot, Disk: s.stagingDisk, Filename: in.Filename, Size: in.Size, PartSize: in.PartSize, SHA256: in.SHA256, State: UploadReceiving, ExpiresAt: s.now().Add(in.TTL)}
	e = s.repo.Update(ctx, func(tx WriteTx) error { return tx.InsertUploadSession(v) })
	return sessionInfo(v), e
}

func (s *Service) admitSession(ctx context.Context, actor Actor, v UploadSession) error {
	if v.Actor != actor {
		return ErrForbidden
	}
	if _, e := s.owner(ctx, v.Owner, v.Slot); e != nil {
		return e
	}
	if v.Disk != s.stagingDisk {
		return ErrForbidden
	}
	return s.allow(ctx, actor, MultipartAction, Target{Owner: v.Owner, Slot: v.Slot})
}

func (s *Service) MultipartStatus(ctx context.Context, actor Actor, id UploadID) (SessionInfo, error) {
	if !id.Valid() {
		return SessionInfo{}, ErrInvalid
	}
	var v UploadSession
	e := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		v, err = tx.UploadSession(id)
		if err != nil {
			return err
		}
		return s.admitSession(ctx, actor, v)
	})
	if e != nil {
		return SessionInfo{}, e
	}
	return sessionInfo(v), nil
}

func expectedPartSize(v UploadSession, number int) int64 {
	count := (v.Size + v.PartSize - 1) / v.PartSize
	if number < 1 || int64(number) > count {
		return 0
	}
	return min(v.PartSize, v.Size-int64(number-1)*v.PartSize)
}

func (s *Service) PutPart(ctx context.Context, actor Actor, id UploadID, number int, digest string, body io.Reader) (SessionInfo, error) {
	if !id.Valid() || !validDigest(digest) || nilDependency(body) {
		return SessionInfo{}, ErrInvalid
	}
	var v UploadSession
	e := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		v, err = tx.UploadSession(id)
		if err != nil {
			return err
		}
		if err = s.admitSession(ctx, actor, v); err != nil {
			return err
		}
		return s.allow(ctx, actor, UploadAction, Target{Owner: v.Owner, Slot: v.Slot})
	})
	if e != nil {
		return SessionInfo{}, e
	}
	if v.State != UploadReceiving || !v.ExpiresAt.After(s.now()) {
		return SessionInfo{}, ErrConflict
	}
	n := expectedPartSize(v, number)
	if n <= 0 {
		return SessionInfo{}, ErrInvalid
	}

	f, e := os.CreateTemp(s.tempDir, "nvl-part-*")
	if e != nil {
		return SessionInfo{}, e
	}
	defer f.Close()
	defer os.Remove(f.Name())
	h := sha256.New()
	size, e := io.Copy(io.MultiWriter(f, h), io.LimitReader(contextReader{ctx, body}, n+1))
	if e != nil {
		return SessionInfo{}, e
	}
	if size != n || hex.EncodeToString(h.Sum(nil)) != digest {
		return SessionInfo{}, ErrConflict
	}
	for _, p := range v.Parts {
		if p.Number == number {
			if p.SHA256 != digest || p.Size != n {
				return SessionInfo{}, ErrConflict
			}
			if e = verifyObject(ctx, s.disks[v.Disk].Store, p.Key, p.Size, p.SHA256); e != nil {
				return SessionInfo{}, e
			}
			return sessionInfo(v), nil
		}
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return SessionInfo{}, e
	}
	name, e := uuid()
	if e != nil {
		return SessionInfo{}, e
	}
	p := UploadPart{Number: number, Key: path.Join(s.disks[v.Disk].Prefix, "multipart", string(id), name+".part"), Size: n, SHA256: digest}
	if e = s.stageWrite(ctx, v.Disk, p.Key, f, size, "application/octet-stream", digest); e != nil {
		return SessionInfo{}, e
	}
	var winner UploadPart
	e = s.repo.Update(ctx, func(tx WriteTx) error {
		cur, e := tx.UploadSession(id)
		if e != nil {
			return e
		}
		if e = s.admitSession(ctx, actor, cur); e != nil {
			return e
		}
		if e = s.allow(ctx, actor, UploadAction, Target{Owner: cur.Owner, Slot: cur.Slot}); e != nil {
			return e
		}
		if cur.State != UploadReceiving || !cur.ExpiresAt.After(s.now()) {
			return ErrConflict
		}
		for _, existing := range cur.Parts {
			if existing.Number == number {
				if existing.Size != n || existing.SHA256 != digest {
					return ErrConflict
				}
				v = cur
				winner = existing
				return s.markGarbage(tx, cur.Disk, p.Key)
			}
		}
		if e = s.publishObject(tx, cur.Disk, p.Key); e != nil {
			return e
		}
		cur.Parts = append(cur.Parts, p)
		v = cur
		return tx.SaveUploadSession(cur)
	})
	if e != nil {
		return SessionInfo{}, e
	}
	if winner.Number != 0 {
		// The bytes verified above were ours. Verify the committed part too.
		if e = verifyObject(ctx, s.disks[v.Disk].Store, winner.Key, n, digest); e != nil {
			return SessionInfo{}, e
		}
	}
	return sessionInfo(v), nil
}

type completionClaim struct {
	ID    UploadID
	Token string
	work  *uploadWork
}

func (s *Service) finishUploadSession(ctx context.Context, tx WriteTx, claim *completionClaim, id AssetID, attachment AttachmentID) error {
	if claim == nil {
		return nil
	}
	v, e := tx.UploadSession(claim.ID)
	if e != nil {
		return e
	}
	if v.State != UploadCompleting || v.LeaseToken != claim.Token || !v.LeaseUntil.After(s.now()) {
		return ErrStale
	}
	if e = s.checkUploadWork(ctx, tx, v, claim.work); e != nil {
		return e
	}
	if e = s.admitSession(ctx, v.Actor, v); e != nil {
		return e
	}
	for _, p := range v.Parts {
		if e = s.markGarbage(tx, v.Disk, p.Key); e != nil {
			return e
		}
	}
	v.State = UploadFinished
	v.Result = id
	v.ResultAttachment = attachment
	v.LeaseToken = ""
	return tx.SaveUploadSession(v)
}

// completionRequests uses the same placement defaults as attachment creation.
// The first encoding is canonical. Older sessions kept either the serialized
// request or only its hash, so replay can require up to three legacy forms.
func completionRequests(slot string, p *Placement, legacy bool) ([]string, error) {
	if p == nil {
		return []string{"null"}, nil
	}
	in := attachInput(UploadInput{Slot: slot}, "", *p)
	if err := validatePlacementFields(&in); err != nil {
		return nil, err
	}
	canonical := *p
	canonical.Collection = in.Collection
	if len(canonical.Metadata) == 0 {
		canonical.Metadata = nil
	}
	forms := []Placement{canonical}
	if legacy && canonical.Collection == slot {
		old := canonical
		old.Collection = ""
		forms = append(forms, old)
	}
	if legacy && canonical.Metadata == nil {
		for _, old := range forms {
			old.Metadata = map[string]string{}
			forms = append(forms, old)
		}
	}
	var requests []string
	for _, form := range forms {
		request, err := json.Marshal(form)
		if err != nil {
			return nil, err
		}
		requests = append(requests, string(request))
	}
	return requests, nil
}

func completionDigest(request string) string {
	h := sha256.Sum256([]byte(request))
	return hex.EncodeToString(h[:])
}

// CompleteMultipart streams exact verified parts into a bounded temporary
// file, verifies the whole requested digest, scans it, and atomically publishes
// the asset, optional placement and completed session.
func (s *Service) CompleteMultipart(ctx context.Context, actor Actor, id UploadID, placement *Placement) (UploadResult, error) {
	return s.completeMultipart(ctx, actor, id, placement, nil)
}

func (s *Service) completeMultipart(ctx context.Context, actor Actor, id UploadID, placement *Placement, queued *uploadWork) (UploadResult, error) {
	if !id.Valid() {
		return UploadResult{}, ErrInvalid
	}
	var v UploadSession
	e := s.repo.Update(ctx, func(tx WriteTx) error {
		var err error
		v, err = tx.UploadSession(id)
		if err != nil {
			return err
		}
		if err = s.admitSession(ctx, actor, v); err != nil {
			return err
		}
		requests, err := completionRequests(v.Slot, placement, v.CompletionHash != "")
		if err != nil {
			return err
		}
		if v.CompletionHash != "" && !slices.ContainsFunc(requests, func(r string) bool { return completionDigest(r) == v.CompletionHash }) {
			return ErrConflict
		}
		if v.State == UploadFinished {
			return nil
		}
		if err = s.checkUploadWork(ctx, tx, v, queued); err != nil {
			return err
		}
		v.CompletionHash = completionDigest(requests[0])
		if !v.ExpiresAt.After(s.now()) || v.State != UploadReceiving && (v.State != UploadCompleting || v.LeaseUntil.After(s.now())) {
			return ErrConflict
		}
		if int64(len(v.Parts)) != (v.Size+v.PartSize-1)/v.PartSize {
			return ErrConflict
		}
		token, err := uuid()
		if err != nil {
			return err
		}
		v.State = UploadCompleting
		v.LeaseToken = token
		v.LeaseUntil = s.now().Add(s.workLease)
		return tx.SaveUploadSession(v)
	})
	if e != nil {
		return UploadResult{}, e
	}
	if v.State == UploadFinished {
		return s.replayCompletion(ctx, actor, v)
	}
	work, cancel := context.WithTimeout(ctx, s.workLease)
	defer cancel()
	claim := completionClaim{ID: id, Token: v.LeaseToken, work: queued}
	// Release only our own claim. If a transaction committed but its
	// acknowledgement was lost, Finished wins and replay finds the result.
	// If another worker acquired the lease, we cannot reset its claim.
	defer s.releaseCompletion(ctx, claim)
	f, e := os.CreateTemp(s.tempDir, "nvl-assembly-*")
	if e != nil {
		return UploadResult{}, e
	}
	defer f.Close()
	defer os.Remove(f.Name())
	sort.Slice(v.Parts, func(i, j int) bool { return v.Parts[i].Number < v.Parts[j].Number })
	h := sha256.New()
	for i, p := range v.Parts {
		if p.Number != i+1 || p.Size != expectedPartSize(v, p.Number) {
			return UploadResult{}, ErrConflict
		}
		r, e := openObject(work, s.disks[v.Disk].Store, p.Key)
		if e != nil {
			return UploadResult{}, e
		}
		ph := sha256.New()
		n, e := io.Copy(io.MultiWriter(f, h, ph), io.LimitReader(contextReader{work, r}, p.Size+1))
		closeErr := r.Close()
		if e != nil {
			return UploadResult{}, e
		}
		if closeErr != nil {
			return UploadResult{}, closeErr
		}
		if n != p.Size || hex.EncodeToString(ph.Sum(nil)) != p.SHA256 {
			return UploadResult{}, ErrConflict
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != v.SHA256 {
		return UploadResult{}, ErrConflict
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return UploadResult{}, e
	}
	a, u, e := s.upload(work, actor, UploadInput{Owner: v.Owner, Slot: v.Slot, Filename: v.Filename, Body: f, ExpectedSize: v.Size, ExpectedSHA256: v.SHA256}, placement, uploadOptions{complete: &claim})
	if e != nil {
		return UploadResult{}, fmt.Errorf("multipart assembly: %w", e)
	}
	return UploadResult{a, u}, nil
}

// Multipart publishes a new asset (never a deduplication hit), so its receipt
// always identifies revision one. The placement itself can have changed.
func (s *Service) replayCompletion(ctx context.Context, actor Actor, v UploadSession) (UploadResult, error) {
	var result UploadResult
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		current, err := tx.Asset(v.Result)
		if err != nil {
			return err
		}
		if current.Deleted || current.Origin != v.Owner || current.OriginSlot != v.Slot {
			return ErrNotFound
		}
		target := Target{Owner: v.Owner, Slot: v.Slot, Asset: &current}
		if err = s.allow(ctx, actor, ViewAction, target); err != nil {
			return err
		}
		if v.ResultAttachment != "" {
			u, err := tx.Attachment(v.ResultAttachment)
			if err != nil {
				return err
			}
			if u.Owner != v.Owner || u.Slot != v.Slot || u.AssetID != current.ID {
				return ErrNotFound
			}
			target.Attachment = &u
			if err = s.allow(ctx, actor, ViewAction, target); err != nil {
				return err
			}
			result.Attachment = u
		}
		published := current
		if current.Revision != 1 {
			published, err = tx.Revision(current.ID, 1)
			if err != nil {
				return err
			}
			if published.ID != current.ID || published.Revision != 1 || published.Deleted || published.Origin != v.Owner || published.OriginSlot != v.Slot || published.Disk != current.Disk || published.Visibility != current.Visibility {
				return ErrConflict
			}
			target.Asset = &published
			if err = s.allow(ctx, actor, ViewAction, target); err != nil {
				return err
			}
		}
		if published.Size != v.Size || published.SHA256 != v.SHA256 {
			return ErrConflict
		}
		result.Asset = published
		return nil
	})
	if err != nil {
		return UploadResult{}, err
	}
	return result, nil
}

func (s *Service) releaseCompletion(ctx context.Context, claim completionClaim) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// Best effort: if the repository is unavailable, the lease still
	// expires and the same request can be recovered.
	_ = s.repo.Update(cleanup, func(tx WriteTx) error {
		v, err := tx.UploadSession(claim.ID)
		if err != nil {
			return err
		}
		if v.State != UploadCompleting || v.LeaseToken != claim.Token {
			return nil
		}
		v.State = UploadReceiving
		v.LeaseToken = ""
		v.CompletionHash = ""
		v.LeaseUntil = time.Time{}
		return tx.SaveUploadSession(v)
	})
}

func (s *Service) abortSession(tx WriteTx, v UploadSession) error {
	if v.State == UploadAborted {
		return nil
	}
	if v.State == UploadFinished || v.State == UploadCompleting && v.LeaseUntil.After(s.now()) {
		return ErrConflict
	}
	for _, p := range v.Parts {
		if e := s.markGarbage(tx, v.Disk, p.Key); e != nil {
			return e
		}
	}
	v.State = UploadAborted
	v.LeaseToken = ""
	return tx.SaveUploadSession(v)
}

func (s *Service) AbortMultipart(ctx context.Context, actor Actor, id UploadID) error {
	if !id.Valid() {
		return ErrInvalid
	}
	return s.repo.Update(ctx, func(tx WriteTx) error {
		v, e := tx.UploadSession(id)
		if e != nil {
			return e
		}
		if e = s.admitSession(ctx, actor, v); e != nil {
			return e
		}
		return s.abortSession(tx, v)
	})
}

func (s *Service) PruneMultipart(ctx context.Context, actor Actor, limit int) (int, error) {
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalid
	}
	if e := s.allow(ctx, actor, ReconcileAction, Target{}); e != nil {
		return 0, e
	}
	count := 0
	e := s.repo.Update(ctx, func(tx WriteTx) error {
		rows, e := tx.DueUploads(s.now(), limit)
		if e != nil {
			return e
		}
		for _, v := range rows {
			if e = s.abortSession(tx, v); e != nil {
				return e
			}
			count++
		}
		return nil
	})
	return count, e
}
