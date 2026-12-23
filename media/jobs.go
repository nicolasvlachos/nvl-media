package media

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

func (s *Service) enqueue(tx WriteTx, kind JobKind, a Asset, label string) (Job, error) {
	return s.enqueueJob(tx, Job{Kind: kind, AssetID: a.ID, Revision: a.Revision, Label: label})
}

func (s *Service) enqueueJob(tx WriteTx, j Job) (Job, error) {
	id, e := uuid()
	if e != nil {
		return Job{}, e
	}
	j.ID = JobID(id)
	j.State = JobPending
	j.MaxAttempts = 5
	j.RunAt = s.now()
	j.LeaseUntil = j.RunAt
	return j, tx.InsertJob(j)
}

func (s *Service) enqueueConversions(tx WriteTx, a Asset, sl Slot, skip bool) error {
	if skip || !sl.AutoConvert || !s.convertible(a.MIME) {
		return nil
	}
	labels := make([]string, len(sl.Conversions))
	for i, def := range sl.Conversions {
		labels[i] = def.Label
	}
	return s.enqueueLabels(tx, a, labels)
}

// enqueueLabels uses one job for all labels, so that the worker reads the
// source once. An index on the label limits how long one can be.
func (s *Service) enqueueLabels(tx WriteTx, a Asset, labels []string) error {
	for len(labels) > 0 {
		group, n := labels[0], 1
		for ; n < len(labels) && len(group)+1+len(labels[n]) <= 1000; n++ {
			group += "," + labels[n]
		}
		if _, err := s.enqueue(tx, GenerateJob, a, group); err != nil {
			return err
		}
		labels = labels[n:]
	}
	return nil
}

func (j Job) labels() []string { return strings.Split(j.Label, ",") }

// missingRecipes returns the recipes among labels that have no variation of
// this revision yet. It ignores recipes that a rebuild has removed.
func missingRecipes(tx ReadTx, source Asset, labels []string) ([]Conversion, error) {
	rows, err := tx.Variations(source.ID)
	if err != nil {
		return nil, err
	}
	var out []Conversion
	for _, def := range source.Definitions {
		if slices.Contains(labels, def.Label) && !slices.ContainsFunc(rows, func(v Variation) bool {
			return v.AssetID == source.ID && v.Label == def.Label && v.SourceRevision == source.Revision
		}) {
			out = append(out, def)
		}
	}
	return out, nil
}

// enqueueMissingConversions runs in the reuse transaction. Explicit
// QueueConversion calls remain independent operator requests.
func (s *Service) enqueueMissingConversions(tx WriteTx, a Asset, sl Slot, skip bool) error {
	if skip || !sl.AutoConvert || !s.convertible(a.MIME) || len(sl.Conversions) == 0 {
		return nil
	}
	rows, err := tx.Variations(a.ID)
	if err != nil {
		return err
	}
	ready := make(map[string]bool)
	for _, v := range rows {
		if v.SourceRevision == a.Revision {
			ready[v.Label] = true
		}
	}
	var labels []string
	for _, def := range sl.Conversions {
		if ready[def.Label] {
			continue
		}
		active, err := tx.HasPendingConversion(a.ID, a.Revision, def.Label)
		if err != nil {
			return err
		}
		if !active {
			labels = append(labels, def.Label)
		}
	}
	return s.enqueueLabels(tx, a, labels)
}

func (s *Service) QueueConversion(ctx context.Context, actor Actor, id AssetID, label string) (Job, error) {
	var out Job
	err := s.repo.Update(ctx, func(tx WriteTx) error {
		a, e := tx.Asset(id)
		if e != nil {
			return e
		}
		if a.Deleted {
			return ErrNotFound
		}
		if e = s.allow(ctx, actor, ConvertAction, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}); e != nil {
			return e
		}
		found := false
		for _, d := range a.Definitions {
			if d.Label == label {
				found = true
				break
			}
		}
		if !found || !s.convertible(a.MIME) {
			return ErrInvalid
		}
		out, e = s.enqueue(tx, GenerateJob, a, label)
		return e
	})
	return out, err
}

type WorkerResult struct {
	Job   Job
	Found bool
}

// RunNext claims one durable job. Leases are fenced at completion; an expired
// worker cannot mark a recovered job completed. Storage mutations themselves
// also use immutable keys and transactional revision/object-state checks.
func (s *Service) RunNext(ctx context.Context, actor Actor) (result WorkerResult, resultErr error) {
	if s.observe != nil {
		start := time.Now()
		defer func() { s.observeJob(start, result, resultErr) }()
	}
	if err := s.allow(ctx, actor, WorkerAction, Target{}); err != nil {
		return WorkerResult{}, err
	}
	var job Job
	var proof *conversionProof
	err := s.repo.Update(ctx, func(tx WriteTx) error {
		// Look ahead by one so that a blocked final status check can yield
		// to other due work without scanning an unbounded queue.
		rows, e := tx.DueJobs(s.now(), 2)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return nil
		}
		job = rows[0]
		if job.Attempts >= job.MaxAttempts {
			if job.Kind == GenerateJob {
				proof, e = s.conversionOutcome(ctx, tx, actor, &job)
				if e == nil && proof != nil {
					return s.leaseJob(tx, &job)
				}
			} else {
				e = s.resolveExhaustion(ctx, tx, actor, &job)
			}
			if e != nil {
				blocked := errors.Is(e, ErrForbidden) || errors.Is(e, ErrConflict) || errors.Is(e, ErrNotFound)
				if len(rows) == 1 || !blocked {
					return e
				}
				// Keep the exhausted attempt count. A subsequent claim checks
				// the session again, without repeating publication.
				job.State = JobPending
				job.FailureCode = "recovery_deferred"
				job.RunAt = s.now().Add(30 * time.Second)
				job.LeaseUntil = job.RunAt
				job.LeaseToken = ""
			}
			return tx.SaveJob(job)
		}
		job.Attempts++
		return s.leaseJob(tx, &job)
	})
	if err != nil {
		return WorkerResult{}, err
	}
	if job.ID == "" {
		return WorkerResult{}, nil
	}
	if job.State != JobRunning {
		s.conversionFailed(ctx, actor, job)
		return WorkerResult{job, true}, nil
	}
	work, cancel := context.WithTimeout(ctx, s.workLease)
	defer cancel()
	var operationErr error
	switch job.Kind {
	case CompleteUploadJob:
		operationErr = s.runQueuedUpload(work, actor, job)
	case GenerateJob:
		if proof != nil {
			// A status check may read but never generate another object.
			operationErr = verifyObject(work, s.disks[proof.disk].Store, proof.variation.Key, proof.variation.Size, proof.digest)
		} else {
			switch labels := job.labels(); {
			case job.Label == "":
				operationErr = s.rebuild(work, actor, job.AssetID, job.Revision, job.Force)
			case len(labels) > 1:
				operationErr = s.generateAll(work, actor, job.AssetID, labels, job.Revision)
			default:
				_, operationErr = s.Generate(work, actor, job.AssetID, job.Label, job.Revision)
			}
		}
	case PurgeJob:
		operationErr = s.PurgeDeleted(work, actor, job.AssetID)
	default:
		operationErr = ErrInvalid
	}
	// Best effort independent completion even if processing context expired.
	complete, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	err = s.repo.Update(complete, func(tx WriteTx) error {
		current, e := tx.Job(job.ID)
		if e != nil {
			return e
		}
		if current.State != JobRunning || current.LeaseToken != job.LeaseToken || !current.LeaseUntil.After(s.now()) {
			return ErrStale
		}
		current.LeaseToken = ""
		if proof != nil {
			// Recheck authorization, pin liveness and immutable identity under
			// the new fence after storage I/O. Preserve an obsolete result.
			check, err := s.conversionOutcome(complete, tx, actor, &current)
			if err != nil {
				return err
			}
			if check != nil && *proof == *check {
				finishVerification(&current, operationErr, s.now())
			}
			job = current
			return tx.SaveJob(current)
		}
		// A missing physical object or an expired staging write is not an
		// obsolete job. Only persisted asset state can establish obsolescence.
		obsolete := false
		if current.Kind == GenerateJob && (errors.Is(operationErr, ErrStale) || errors.Is(operationErr, ErrNotFound)) {
			a, lookupErr := tx.Asset(current.AssetID)
			if lookupErr != nil && !errors.Is(lookupErr, ErrNotFound) {
				return lookupErr
			}
			obsolete = errors.Is(lookupErr, ErrNotFound)
			if !obsolete {
				active, e := conversionActive(tx, a, current.Revision)
				if e != nil {
					return e
				}
				obsolete = !active
			}
		}
		if current.Kind == GenerateJob && current.Label != "" && errors.Is(operationErr, ErrInvalid) {
			// A rebuild can remove the recipe while its job is still queued.
			source, lookupErr := tx.Revision(current.AssetID, current.Revision)
			if lookupErr != nil && !errors.Is(lookupErr, ErrNotFound) {
				return lookupErr
			}
			obsolete = lookupErr == nil && !slices.ContainsFunc(source.Definitions, func(d Conversion) bool { return slices.Contains(current.labels(), d.Label) })
		}
		switch {
		case obsolete:
			current.State = JobSucceeded
			current.FailureCode = "obsolete"
		case operationErr == nil:
			current.State = JobSucceeded
			current.FailureCode = ""
		case errors.Is(operationErr, ErrForbidden), errors.Is(operationErr, ErrInvalid):
			current.State = JobFailed
			current.FailureCode = "operation_rejected"
		case current.Attempts >= current.MaxAttempts:
			if e = s.resolveExhaustion(complete, tx, actor, &current); e != nil {
				return e
			}
		default:
			current.State = JobPending
			current.FailureCode = "retryable_failure"
			current.RunAt = s.now().Add(time.Duration(1<<min(current.Attempts, 8)) * time.Second)
		}
		job = current
		return tx.SaveJob(job)
	})
	if err == nil {
		s.conversionFailed(complete, actor, job)
	}
	return WorkerResult{job, true}, err
}

// conversionOutcome has already set the default failed state. Missing or
// inconsistent bytes disprove success. An interrupted read proves neither.
func finishVerification(j *Job, err error, now time.Time) {
	switch {
	case err == nil:
		j.State = JobSucceeded
		j.FailureCode = ""
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict), errors.Is(err, ErrInvalid), errors.Is(err, ErrForbidden):
		return
	default:
		const retries = 3
		if j.VerificationFailures >= retries {
			j.FailureCode = "verification_unavailable"
			return
		}
		// Separate, persisted budget. None of these checks can render or write bytes.
		delay := time.Second << j.VerificationFailures
		j.VerificationFailures++
		j.State = JobPending
		j.FailureCode = "verification_deferred"
		j.RunAt = now.Add(delay + rand.N(delay))
		j.LeaseUntil = j.RunAt
	}
}

func (s *Service) leaseJob(tx WriteTx, j *Job) error {
	token, err := uuid()
	if err != nil {
		return err
	}
	j.State = JobRunning
	j.LeaseToken = token
	j.LeaseUntil = s.now().Add(s.workLease)
	return tx.SaveJob(*j)
}

type conversionProof struct {
	disk, sourceKey, digest string
	variation               Variation
}

// conversionOutcome resolves an exhausted job without another attempt.
// Only a matching live result needs a leased read outside the transaction.
func (s *Service) conversionOutcome(ctx context.Context, tx ReadTx, actor Actor, j *Job) (*conversionProof, error) {
	j.State = JobFailed
	j.FailureCode = "attempts_exhausted"
	j.LeaseToken = ""
	a, err := tx.Asset(j.AssetID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	active := false
	if err == nil {
		active, err = conversionActive(tx, a, j.Revision)
		if err != nil {
			return nil, err
		}
	}
	if !active {
		j.State = JobSucceeded
		j.FailureCode = "obsolete"
		return nil, nil
	}
	source, err := s.authorizedRevision(ctx, tx, actor, a, j.Revision)
	if err != nil {
		return nil, err
	}
	if disk, ok := s.disks[source.Disk]; !ok || !permits(disk, source.Visibility) {
		return nil, ErrForbidden
	}
	if j.Label == "" {
		// A forced rebuild leaves nothing to compare, so it stays failed.
		plan, err := s.rebuildPlan(tx, source, false)
		if err == nil && !j.Force && !plan.needed {
			j.State, j.FailureCode = JobSucceeded, ""
		}
		return nil, err
	}
	if labels := j.labels(); len(labels) > 1 {
		missing, err := missingRecipes(tx, source, labels)
		if err == nil && len(missing) == 0 {
			j.State, j.FailureCode = JobSucceeded, ""
		}
		return nil, err
	}
	vs, err := tx.Variations(j.AssetID)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		if v.AssetID != j.AssetID || v.SourceRevision != j.Revision || v.Label != j.Label {
			continue
		}
		o, err := tx.Object(source.Disk, v.Key)
		if err != nil {
			return nil, err
		}
		if v.Size < 1 || v.Size > maxVariationBytes || !o.WriteConfirmed || o.State != ObjectLive || o.ExpectedSHA256 == "" {
			return nil, nil
		}
		return &conversionProof{source.Disk, source.Key, o.ExpectedSHA256, v}, nil
	}
	return nil, nil
}

// JobInfo is an operator-facing status projection. It excludes fencing tokens,
// provider keys and raw infrastructure errors. WorkerAction is required.
type JobInfo struct {
	ID          JobID     `json:"id"`
	Kind        JobKind   `json:"kind"`
	State       JobState  `json:"state"`
	AssetID     AssetID   `json:"asset_id,omitempty"`
	UploadID    UploadID  `json:"upload_id,omitempty"`
	Revision    Revision  `json:"revision,omitempty"`
	Label       string    `json:"label,omitempty"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	RunAt       time.Time `json:"run_at"`
	FailureCode string    `json:"failure_code,omitempty"`
}

func jobInfo(j Job) JobInfo {
	return JobInfo{ID: j.ID, Kind: j.Kind, State: j.State, UploadID: j.UploadID, AssetID: j.AssetID, Revision: j.Revision, Label: j.Label, Attempts: j.Attempts, MaxAttempts: j.MaxAttempts, RunAt: j.RunAt.UTC(), FailureCode: j.FailureCode}
}

// ReadJob returns a durable job's current status for an authorized operator.
func (s *Service) ReadJob(ctx context.Context, actor Actor, id JobID) (JobInfo, error) {
	if !id.Valid() {
		return JobInfo{}, ErrInvalid
	}
	if err := s.allow(ctx, actor, WorkerAction, Target{}); err != nil {
		return JobInfo{}, err
	}
	var j Job
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		j, err = tx.Job(id)
		return err
	})
	if err != nil {
		return JobInfo{}, err
	}
	return jobInfo(j), nil
}

// RetryJob resets a failed job after an operator repairs the underlying
// issue. It never resets an active lease, replays a successful job, or
// resurrects work for a retired source revision.
func (s *Service) RetryJob(ctx context.Context, actor Actor, id JobID) (JobInfo, error) {
	if !id.Valid() {
		return JobInfo{}, ErrInvalid
	}
	if err := s.allow(ctx, actor, WorkerAction, Target{}); err != nil {
		return JobInfo{}, err
	}
	var j Job
	err := s.repo.Update(ctx, func(tx WriteTx) error {
		var err error
		j, err = tx.Job(id)
		if err != nil {
			return err
		}
		if j.State != JobFailed {
			return ErrConflict
		}
		switch j.Kind {
		case CompleteUploadJob:
			if _, err = s.queuedUpload(ctx, tx, actor, j); err != nil {
				return err
			}
		case GenerateJob:
			a, err := tx.Asset(j.AssetID)
			if err != nil {
				return err
			}
			if a.Deleted {
				return ErrStale
			}
			if _, err = s.authorizedRevision(ctx, tx, actor, a, j.Revision); err != nil {
				return err
			}
		case PurgeJob:
			a, err := tx.Asset(j.AssetID)
			if err != nil {
				return err
			}
			target := Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a}
			if !a.Deleted {
				return ErrConflict
			}
			if err = s.allow(ctx, actor, PurgeAction, target); err != nil {
				return err
			}
		default:
			return ErrInvalid
		}
		j.State = JobPending
		j.Attempts = 0
		j.VerificationFailures = 0
		j.RunAt = s.now()
		j.LeaseUntil = j.RunAt
		j.LeaseToken = ""
		j.FailureCode = ""
		return tx.SaveJob(j)
	})
	if err != nil {
		return JobInfo{}, err
	}
	return jobInfo(j), nil
}
