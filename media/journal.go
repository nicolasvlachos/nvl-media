package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

func (s *Service) now() time.Time { return s.clock().UTC() }

func (s *Service) stage(ctx context.Context, disk, key string) (ObjectRecord, error) {
	v := ObjectRecord{Disk: disk, Key: key, State: ObjectStaging, CreatedAt: s.now(), NotBefore: s.now().Add(s.stageTTL)}
	err := s.repo.Update(ctx, func(tx WriteTx) error { return tx.InsertObject(v) })
	return v, err
}

func (s *Service) stageWrite(ctx context.Context, disk, key string, src io.Reader, n int64, mime, digest string) error {
	_, err := s.stage(ctx, disk, key)
	if err != nil {
		return err
	}
	// Once the deadline elapses, publication is forbidden even if storage
	// reports a late successful write.
	work, cancel := context.WithTimeout(ctx, s.stageTTL)
	defer cancel()
	store := s.disks[disk].Store
	if err = store.Put(work, key, src, n, mime); err != nil {
		if errors.Is(err, ErrObjectExists) || errors.Is(err, ErrWriteConflict) {
			// A concurrent write may own the key. Neither an exclusive-create
			// collision nor a retryable conflict proves that we may delete it.
			protect, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer stop()
			protectErr := s.repo.Update(protect, func(tx WriteTx) error {
				current, e := tx.Object(disk, key)
				if e != nil {
					return e
				}
				if current.State != ObjectStaging {
					return ErrConflict
				}
				current.State = ObjectProtected
				return tx.SaveObject(current)
			})
			return errors.Join(err, protectErr)
		}
		return fmt.Errorf("stage storage object: %w", err)
	}
	// Record ownership even when readback fails or the caller cancels. A
	// crash or an unacknowledged write leaves the reservation quarantined.
	confirm, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if err = s.repo.Update(confirm, func(tx WriteTx) error {
		v, e := tx.Object(disk, key)
		if e != nil {
			return e
		}
		if v.State != ObjectStaging || v.WriteConfirmed {
			return ErrConflict
		}
		v.WriteConfirmed = true
		v.ExpectedSHA256 = digest
		return tx.SaveObject(v)
	}); err != nil {
		return fmt.Errorf("confirm storage write: %w", err)
	}
	if err = verifyObject(work, store, key, n, digest); err != nil {
		return fmt.Errorf("verify storage write: %w", err)
	}
	return work.Err()
}

func (s *Service) publishObject(tx WriteTx, disk, key string) error {
	v, err := tx.Object(disk, key)
	if err != nil {
		return err
	}
	if !v.WriteConfirmed || v.State != ObjectStaging || !v.NotBefore.After(s.now()) {
		return ErrStale
	}
	v.State = ObjectLive
	return tx.SaveObject(v)
}

func (s *Service) markGarbage(tx WriteTx, disk, key string) error {
	v, err := tx.Object(disk, key)
	if err != nil {
		return err
	}
	if v.State == ObjectRemoved {
		return nil
	}
	if !v.WriteConfirmed || v.State == ObjectProtected {
		return ErrConflict
	}
	if v.State == ObjectGarbage {
		return nil
	}
	v.State = ObjectGarbage
	v.NotBefore = s.now()
	return tx.SaveObject(v)
}

type ReconcileReport struct{ Examined, Removed, Failed int }

// Reconcile removes only journaled keys that are no longer publishable.
// It never inventories/deletes an entire bucket or any untracked object.
func (s *Service) Reconcile(ctx context.Context, actor Actor, limit int) (result ReconcileReport, resultErr error) {
	if s.observe != nil {
		start := time.Now()
		defer func() {
			o := Observation{Operation: "reconcile", Examined: result.Examined, Removed: result.Removed, Failed: result.Failed}
			if result.Failed > 0 {
				o.Outcome = "failed"
				if result.Removed > 0 {
					o.Outcome = "partial"
				}
			}
			s.observe.emit(start, o, resultErr)
		}()
	}
	if limit < 1 || limit > 1000 {
		return ReconcileReport{}, ErrInvalid
	}
	if err := s.allow(ctx, actor, ReconcileAction, Target{}); err != nil {
		return ReconcileReport{}, err
	}
	var rows []ObjectRecord
	err := s.repo.Update(ctx, func(tx WriteTx) error {
		vs, e := tx.DueObjects(s.now(), limit)
		if e != nil {
			return e
		}
		for _, v := range vs {
			if !v.WriteConfirmed || (v.State != ObjectStaging && v.State != ObjectGarbage && v.State != ObjectRemoved) {
				continue
			}
			v.State = ObjectGarbage
			// Claim a bounded interval. Concurrent sweepers do not all issue
			// immediate deletes; a crashed sweeper is retried later.
			v.NotBefore = s.now().Add(s.workLease)
			v.Attempts++
			if e = tx.SaveObject(v); e != nil {
				return e
			}
			rows = append(rows, v)
		}
		return nil
	})
	if err != nil {
		return ReconcileReport{}, err
	}
	report := ReconcileReport{Examined: len(rows)}
	for _, v := range rows {
		if err = s.removeGarbage(ctx, v); err != nil {
			report.Failed++
		} else {
			report.Removed++
		}
	}
	return report, nil
}

// removeGarbage never transitions an object to live. Removed keys are
// periodically rechecked to catch a provider write that finished after expiry.
func (s *Service) removeGarbage(ctx context.Context, v ObjectRecord) error {
	if v.State == ObjectRemoved {
		return nil
	}
	if !v.WriteConfirmed || v.State != ObjectGarbage {
		return ErrConflict
	}
	d, ok := s.disks[v.Disk]
	if !ok {
		return ErrInvalid
	}
	if err := d.Store.Delete(ctx, v.Key); err != nil {
		return err
	}
	return s.repo.Update(ctx, func(tx WriteTx) error {
		cur, e := tx.Object(v.Disk, v.Key)
		if e != nil {
			return e
		}
		if cur.State != ObjectGarbage && cur.State != ObjectRemoved {
			return ErrConflict
		}
		cur.State = ObjectRemoved
		cur.NotBefore = s.now().Add(24 * time.Hour)
		return tx.SaveObject(cur)
	})
}
