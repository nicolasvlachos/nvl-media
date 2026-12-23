package media

import (
	"context"
	"encoding/json"
	"slices"
)

// QueueMultipartCompletion reserves one fully staged upload for publication
// and attachment. The job and reservation commit with the owner when the
// repository supports OwnerTransactions. An identical request returns its ID.
func (s *Service) QueueMultipartCompletion(ctx context.Context, actor Actor, id UploadID, placement Placement) (JobID, error) {
	if !id.Valid() {
		return "", ErrInvalid
	}
	var result JobID
	err := s.updateOwner(ctx, func(ctx context.Context, tx WriteTx) error {
		v, err := tx.UploadSession(id)
		if err != nil {
			return err
		}
		if err = s.admitSession(ctx, actor, v); err != nil {
			return err
		}
		if err = s.allow(ctx, actor, UploadAction, Target{Owner: v.Owner, Slot: v.Slot}); err != nil {
			return err
		}
		requests, err := completionRequests(v.Slot, &placement, v.CompletionJob != "")
		if err != nil {
			return err
		}
		if v.State == UploadAborted || v.State != UploadFinished && !v.ExpiresAt.After(s.now()) {
			return ErrConflict
		}
		if v.CompletionJob != "" {
			if !slices.Contains(requests, v.QueuedPlacement) {
				return ErrConflict
			}
			result = v.CompletionJob
			return nil
		}
		if v.State != UploadReceiving || int64(len(v.Parts)) != (v.Size+v.PartSize-1)/v.PartSize {
			return ErrConflict
		}
		j, err := s.enqueueJob(tx, Job{Kind: CompleteUploadJob, UploadID: id})
		if err != nil {
			return err
		}
		v.CompletionJob = j.ID
		v.QueuedPlacement = requests[0]
		result = j.ID
		return tx.SaveUploadSession(v)
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

type uploadWork struct {
	worker Actor
	job    Job
}

func (s *Service) queuedUpload(ctx context.Context, tx ReadTx, worker Actor, j Job) (UploadSession, error) {
	if !j.UploadID.Valid() {
		return UploadSession{}, ErrInvalid
	}
	v, err := tx.UploadSession(j.UploadID)
	if err != nil {
		return UploadSession{}, err
	}
	if v.CompletionJob != j.ID || v.QueuedPlacement == "" || v.State == UploadAborted || v.State != UploadFinished && !v.ExpiresAt.After(s.now()) {
		return UploadSession{}, ErrInvalid
	}
	return v, s.allow(ctx, worker, MultipartAction, Target{Owner: v.Owner, Slot: v.Slot})
}

func (s *Service) runQueuedUpload(ctx context.Context, worker Actor, job Job) error {
	var v UploadSession
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		v, err = s.queuedUpload(ctx, tx, worker, job)
		return err
	})
	// A lost commit acknowledgement must not cause another publication.
	if err != nil || v.State == UploadFinished {
		return err
	}
	var placement Placement
	if err = json.Unmarshal([]byte(v.QueuedPlacement), &placement); err != nil {
		return ErrInvalid
	}
	_, err = s.completeMultipart(ctx, v.Actor, v.ID, &placement, &uploadWork{worker: worker, job: job})
	return err
}

// Check both at claim and at publication. The job lease starts earlier
// than the multipart lease and may already have expired or been reclaimed.
func (s *Service) checkUploadWork(ctx context.Context, tx ReadTx, v UploadSession, work *uploadWork) error {
	if work == nil {
		if v.CompletionJob != "" {
			return ErrConflict
		}
		return nil
	}
	if work.job.ID != v.CompletionJob {
		return ErrStale
	}
	j, err := tx.Job(v.CompletionJob)
	if err != nil {
		return err
	}
	if j.Kind != CompleteUploadJob || j.UploadID != v.ID || j.State != JobRunning || j.LeaseToken != work.job.LeaseToken || !j.LeaseUntil.After(s.now()) {
		return ErrStale
	}
	return s.allow(ctx, work.worker, MultipartAction, Target{Owner: v.Owner, Slot: v.Slot})
}

// resolveExhaustion runs under the job lock both when the last attempt
// fails and when a worker reclaims an expired final lease. A publication
// can have committed before either its reply or the status write was lost.
func (s *Service) resolveExhaustion(ctx context.Context, tx ReadTx, worker Actor, j *Job) error {
	if j.Kind == GenerateJob {
		// A commit acknowledgement can be lost even when Generate returns an
		// error. Schedule a fenced read without resetting the render budget.
		proof, err := s.conversionOutcome(ctx, tx, worker, j)
		if err != nil {
			return err
		}
		if proof != nil {
			j.State = JobPending
			j.FailureCode = "verification_pending"
			j.RunAt = s.now()
			j.LeaseUntil = j.RunAt
		}
		return nil
	}
	j.State = JobFailed
	j.FailureCode = "attempts_exhausted"
	j.LeaseToken = ""
	if j.Kind == PurgeJob {
		a, err := tx.Asset(j.AssetID)
		if err != nil {
			return err
		}
		if !a.Deleted || a.Revision != j.Revision {
			return ErrConflict
		}
		if err = s.allow(ctx, worker, PurgeAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); err != nil {
			return err
		}
		removed := true
		err = eachPurgeKey(tx, a, func(disk, key string) error {
			o, err := tx.Object(disk, key)
			if err != nil {
				return err
			}
			if !o.WriteConfirmed || o.State != ObjectRemoved {
				removed = false
			}
			return nil
		})
		if err != nil {
			return err
		}
		if removed {
			j.State = JobSucceeded
			j.FailureCode = ""
		}
		return nil
	}
	if j.Kind != CompleteUploadJob {
		return nil
	}
	v, err := tx.UploadSession(j.UploadID)
	if err != nil {
		// Leave the result unresolved. A later worker can retry the lookup.
		return err
	}
	if v.State != UploadFinished {
		return nil
	}
	if v.ID != j.UploadID || v.CompletionJob != j.ID || v.QueuedPlacement == "" || !v.Result.Valid() || !v.ResultAttachment.Valid() {
		return ErrConflict
	}
	if err = s.allow(ctx, worker, MultipartAction, Target{Owner: v.Owner, Slot: v.Slot}); err != nil {
		return err
	}
	j.State = JobSucceeded
	j.FailureCode = ""
	return nil
}
