package media

import (
	"context"
	"errors"
	"time"
)

// UnusedFilter selects assets that no attachment uses and whose UpdatedAt is
// earlier than Before. Losing the last attachment sets UpdatedAt, so a cutoff
// in the past gives detached files a grace period.
type UnusedFilter struct {
	// Owner limits the result to assets that originate there. Empty means all.
	Owner  OwnerRef
	Before time.Time
	// IncludeLibrary adds reusable public assets, which are often kept
	// unattached on purpose.
	IncludeLibrary bool
	After          AssetID
	Limit          int
}

// RevisionFilter selects source revisions replaced before Before.
type RevisionFilter struct {
	// Owner limits the result to assets that originate there. Empty means all.
	Owner  OwnerRef
	Before time.Time
	After  AssetID
	Limit  int
	// DryRun reports eligible revisions without retiring them.
	DryRun bool
}

// UnusedAsset is an operator projection. Origin and Slot say where it was uploaded.
type UnusedAsset struct {
	Asset  Summary
	Origin OwnerRef
	Slot   string
}

// UnusedPage has an empty Next on the last page. Denied counts assets the
// actor may not delete.
type UnusedPage struct {
	Assets []UnusedAsset
	Denied int
	Next   AssetID
}

// PruneReport describes one page. Examined and Denied count assets. An asset
// that changed after selection is examined and left alone. Pruned
// counts deleted assets or retired revisions. Next is empty on the last page.
type PruneReport struct {
	Examined, Pruned, Denied int
	Next                     AssetID
	conflicts                int
}

// MaintenanceReader is an optional read-transaction capability. Both methods
// return assets that are not deleted, by ascending ID after the given one.
// An empty owner matches every origin. The before bound is exclusive.
type MaintenanceReader interface {
	// UnusedAssets returns assets without attachments whose UpdatedAt is
	// before the bound. Omit reusable assets unless library is true.
	UnusedAssets(owner OwnerRef, before time.Time, library bool, after AssetID, limit int) ([]Asset, error)
	// SupersededAssets returns current assets with at least one older,
	// unpinned revision whose successor's UpdatedAt is before the bound and
	// that still has a confirmed live original or variation.
	SupersededAssets(owner OwnerRef, before time.Time, after AssetID, limit int) ([]Asset, error)
}

// UnusedAssets lists what PruneUnused would delete, including private assets
// that Catalog and SearchLibrary never show. It requires the same grants.
func (s *Service) UnusedAssets(ctx context.Context, actor Actor, f UnusedFilter) (UnusedPage, error) {
	if err := s.maintenance(ctx, actor, f.Owner, f.Before, f.After, &f.Limit); err != nil {
		return UnusedPage{}, err
	}
	page := UnusedPage{Assets: []UnusedAsset{}}
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		page = UnusedPage{Assets: []UnusedAsset{}}
		rows, next, err := f.scan(tx)
		if err != nil {
			return err
		}
		page.Next = next
		for _, a := range rows {
			ok, err := s.granted(ctx, actor, DeleteAction, a)
			if err != nil {
				return err
			}
			if !ok {
				page.Denied++
				continue
			}
			page.Assets = append(page.Assets, UnusedAsset{Asset: a.Summary(), Origin: a.Origin, Slot: a.OriginSlot})
		}
		return nil
	})
	if err != nil {
		return UnusedPage{}, err
	}
	return page, nil
}

// PruneUnused deletes one page of unused assets and queues their purge jobs,
// as DeleteUnused does. It requires ReconcileAction, and DeleteAction for each
// asset. An asset without that grant is counted and left in place.
func (s *Service) PruneUnused(ctx context.Context, actor Actor, f UnusedFilter) (PruneReport, error) {
	if err := s.maintenance(ctx, actor, f.Owner, f.Before, f.After, &f.Limit); err != nil {
		return PruneReport{}, err
	}
	var deleted []Asset
	report, err := s.prune(ctx, f.scan, func(ctx context.Context, tx WriteTx, a Asset, report *PruneReport) error {
		if !f.matches(a) {
			return nil
		}
		uses, err := tx.Usages(a.ID)
		if err != nil || len(uses) > 0 {
			return err
		}
		ok, err := s.granted(ctx, actor, DeleteAction, a)
		if err != nil {
			return err
		}
		if !ok {
			report.Denied++
			return nil
		}
		report.Pruned++
		// The report restarts if a repository retries the callback.
		deleted = append(deleted[:report.Pruned-1], a)
		if err = s.deleteTx(tx, a); err != nil {
			return err
		}
		return s.beforeCommitTx(ctx, assetEvent(EventDeleted, actor, a, ""))
	})
	if err != nil {
		return report, err
	}
	for _, a := range deleted {
		s.emit(ctx, assetEvent(EventDeleted, actor, a, ""))
	}
	return report, nil
}

// PruneRevisions retires originals and variations of replaced sources that no
// attachment pins. Reconcile then removes the bytes. Revision records remain.
// It requires ReconcileAction, and PurgeAction for each asset.
func (s *Service) PruneRevisions(ctx context.Context, actor Actor, f RevisionFilter) (PruneReport, error) {
	if err := s.maintenance(ctx, actor, f.Owner, f.Before, f.After, &f.Limit); err != nil {
		return PruneReport{}, err
	}
	return s.prune(ctx, f.scan, func(ctx context.Context, tx WriteTx, a Asset, report *PruneReport) error {
		if a.Deleted || f.Owner != (OwnerRef{}) && a.Origin != f.Owner {
			return nil
		}
		ok, err := s.granted(ctx, actor, PurgeAction, a)
		if err != nil {
			return err
		}
		if !ok {
			report.Denied++
			return nil
		}
		n, err := s.retireRevisions(tx, a, f)
		report.Pruned += n
		return err
	})
}

// prune selects a page in a read transaction, because a scan can take long
// enough to matter while holding the mutation lock. Each asset is then read
// again under the lock, and visit must repeat every selection rule.
func (s *Service) prune(ctx context.Context, scan func(ReadTx) ([]Asset, AssetID, error), visit func(context.Context, WriteTx, Asset, *PruneReport) error) (PruneReport, error) {
	var rows []Asset
	var next AssetID
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		rows, next, err = scan(tx)
		return err
	})
	if err != nil || len(rows) == 0 {
		return PruneReport{}, err
	}
	var report PruneReport
	err = s.updateWithEvents(ctx, func(ctx context.Context, tx WriteTx) error {
		report = PruneReport{Examined: len(rows), Next: next}
		for _, row := range rows {
			a, err := tx.Asset(row.ID)
			if err != nil {
				return err
			}
			if err = visit(ctx, tx, a, &report); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return PruneReport{}, err
	}
	return report, nil
}

// retireRevisions relies on two rules: only a current source can be pinned,
// and variations are only published for current or pinned sources. An unpinned
// older revision therefore never becomes readable again.
func (s *Service) retireRevisions(tx WriteTx, a Asset, f RevisionFilter) (int, error) {
	revisions, err := tx.Revisions(a.ID)
	if err != nil {
		return 0, err
	}
	variations, err := tx.Variations(a.ID)
	if err != nil {
		return 0, err
	}
	retired := 0
	for i, r := range revisions {
		if r.Revision >= a.Revision || i+1 == len(revisions) || !revisions[i+1].UpdatedAt.Before(f.Before) {
			continue
		}
		pinned, err := tx.HasPin(a.ID, r.Revision)
		if err != nil {
			return 0, err
		}
		if pinned {
			continue
		}
		keys := []string{r.Key}
		for _, v := range variations {
			if v.SourceRevision == r.Revision {
				keys = append(keys, v.Key)
			}
		}
		live := false
		for _, key := range keys {
			o, err := tx.Object(r.Disk, key)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return 0, err
			}
			// Protected and unconfirmed keys stay for manual review.
			if o.State != ObjectLive || !o.WriteConfirmed {
				continue
			}
			live = true
			if !f.DryRun {
				if err = s.markGarbage(tx, r.Disk, key); err != nil {
					return 0, err
				}
			}
		}
		if live {
			retired++
		}
	}
	return retired, nil
}

func (s *Service) maintenance(ctx context.Context, actor Actor, owner OwnerRef, before time.Time, after AssetID, limit *int) error {
	if *limit == 0 {
		*limit = 100
	}
	// The owner may already be gone from the host, so it is not admitted here.
	if *limit < 1 || *limit > 100 || before.IsZero() || after != "" && !after.Valid() || owner != (OwnerRef{}) && !validOwner(owner) {
		return ErrInvalid
	}
	return s.allow(ctx, actor, ReconcileAction, Target{Owner: owner})
}

// granted separates a denied asset, which a page can skip, from a policy failure.
func (s *Service) granted(ctx context.Context, actor Actor, op Action, a Asset) (bool, error) {
	err := s.allow(ctx, actor, op, Target{Owner: a.Origin, Slot: a.OriginSlot, Asset: &a})
	if errors.Is(err, ErrForbidden) {
		return false, nil
	}
	return err == nil, err
}

func (f UnusedFilter) scan(tx ReadTx) ([]Asset, AssetID, error) {
	store, ok := tx.(MaintenanceReader)
	if !ok {
		return nil, "", ErrInvalid
	}
	rows, err := store.UnusedAssets(f.Owner, f.Before, f.IncludeLibrary, f.After, f.Limit+1)
	return maintenancePage(rows, f.Limit, err)
}

func (f UnusedFilter) matches(a Asset) bool {
	return !a.Deleted && a.UpdatedAt.Before(f.Before) && (f.IncludeLibrary || !a.Reusable) && (f.Owner == OwnerRef{} || a.Origin == f.Owner)
}

func (f RevisionFilter) scan(tx ReadTx) ([]Asset, AssetID, error) {
	store, ok := tx.(MaintenanceReader)
	if !ok {
		return nil, "", ErrInvalid
	}
	rows, err := store.SupersededAssets(f.Owner, f.Before, f.After, f.Limit+1)
	return maintenancePage(rows, f.Limit, err)
}

func maintenancePage(rows []Asset, limit int, err error) ([]Asset, AssetID, error) {
	if err != nil || len(rows) <= limit {
		return rows, "", err
	}
	return rows[:limit], rows[limit-1].ID, nil
}
