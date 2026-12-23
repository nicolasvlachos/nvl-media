package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// RebuildFilter selects assets by the owner type and slot they were uploaded
// to. Leave both empty to include every configured slot.
type RebuildFilter struct {
	OwnerType, Slot string
	// Force renders every recipe again, such as after a processor upgrade.
	Force bool
	// DryRun counts what would be queued.
	DryRun bool
	After  AssetID
	Limit  int
}

// RebuildReport describes one page of assets. Next is empty on the last page.
type RebuildReport struct {
	Examined, Queued, Denied int
	// Conflicts counts assets left alone because the rebuild would lose a
	// thumbnail: another slot that uses the asset still lists a recipe the
	// origin slot no longer has, or the processor cannot read the file.
	Conflicts int
	Next      AssetID
}

// ConversionReader is an optional read-transaction capability. SlotAssets
// returns assets that are not deleted, by ascending ID after the given one.
// Empty owner type and slot match every origin.
type ConversionReader interface {
	SlotAssets(ownerType, slot string, after AssetID, limit int) ([]Asset, error)
}

// ConversionWriter is an optional write-transaction capability that lets a
// rebuild swap variations and the recipes stored with a revision.
type ConversionWriter interface {
	SaveRevision(Asset) error
	DeleteVariation(AssetID, string, Revision) error
}

// RebuildConversions compares one page of current sources with their slot's
// recipes and queues a job for each asset that differs. It renders changed
// recipes and, with AutoConvert, missing ones. It also removes variations of
// deleted recipes. Existing variations stay available until their
// replacements are ready. Older pinned revisions keep their variations.
// It requires WorkerAction, and ConvertAction for each asset it queues.
func (s *Service) RebuildConversions(ctx context.Context, actor Actor, f RebuildFilter) (RebuildReport, error) {
	if f.Limit == 0 {
		f.Limit = 100
	}
	if f.Limit < 1 || f.Limit > 100 || f.After != "" && !f.After.Valid() || (f.OwnerType == "") != (f.Slot == "") {
		return RebuildReport{}, ErrInvalid
	}
	if _, ok := s.slots[f.OwnerType][f.Slot]; f.Slot != "" && !ok {
		return RebuildReport{}, ErrInvalid
	}
	if err := s.allow(ctx, actor, WorkerAction, Target{}); err != nil {
		return RebuildReport{}, err
	}
	r, err := s.prune(ctx, f.scan, func(ctx context.Context, tx WriteTx, a Asset, report *PruneReport) error {
		plan, err := s.rebuildPlan(tx, a, f.Force)
		if err != nil || !plan.needed {
			return err
		}
		if plan.conflict {
			report.conflicts++
			return nil
		}
		ok, err := s.granted(ctx, actor, ConvertAction, a)
		if err != nil {
			return err
		}
		if !ok {
			report.Denied++
			return nil
		}
		if !f.Force {
			active, err := tx.HasPendingConversion(a.ID, a.Revision, "")
			if err != nil || active {
				return err
			}
		}
		report.Pruned++
		if f.DryRun {
			return nil
		}
		_, err = s.enqueueJob(tx, Job{Kind: GenerateJob, AssetID: a.ID, Revision: a.Revision, Force: f.Force})
		return err
	})
	return RebuildReport{r.Examined, r.Pruned, r.Denied, r.conflicts, r.Next}, err
}

func (f RebuildFilter) scan(tx ReadTx) ([]Asset, AssetID, error) {
	store, ok := tx.(ConversionReader)
	if !ok {
		return nil, "", ErrInvalid
	}
	rows, err := store.SlotAssets(f.OwnerType, f.Slot, f.After, f.Limit+1)
	return maintenancePage(rows, f.Limit, err)
}

type rebuildPlan struct {
	needed      bool
	conflict    bool
	definitions []Conversion
	render      []Conversion
	// retire holds every variation that is out of date or replaced.
	retire []Variation
}

// rebuildPlan compares the current revision with its origin slot.
func (s *Service) rebuildPlan(tx ReadTx, a Asset, force bool) (rebuildPlan, error) {
	sl, ok := s.slots[a.Origin.Type][a.OriginSlot]
	if !ok || a.Deleted {
		return rebuildPlan{}, nil
	}
	rows, err := tx.Variations(a.ID)
	if err != nil {
		return rebuildPlan{}, err
	}
	uses, err := tx.Usages(a.ID)
	if err != nil {
		return rebuildPlan{}, err
	}
	changed := !slices.Equal(sl.Conversions, a.Definitions)
	p := rebuildPlan{definitions: slices.Clone(sl.Conversions), needed: changed}
	var automatic []Conversion
	if sl.AutoConvert {
		automatic = sl.Conversions
	}
	for _, u := range uses {
		consumer, ok := s.slots[u.Owner.Type][u.Slot]
		if !ok || u.PinnedRevision > 0 && u.PinnedRevision != a.Revision {
			continue
		}
		for _, d := range consumer.Conversions {
			if !slices.Contains(sl.Conversions, d) {
				p.conflict = p.conflict || changed
			} else if consumer.AutoConvert && !slices.Contains(automatic, d) {
				automatic = append(slices.Clip(automatic), d)
			}
		}
	}
	ready := map[string]bool{}
	convertible := s.convertible(a.MIME)
	for _, v := range rows {
		if v.SourceRevision != a.Revision {
			continue
		}
		ready[v.Label] = true
		i := slices.IndexFunc(sl.Conversions, func(d Conversion) bool { return d.Label == v.Label })
		if i < 0 || force && convertible || !slices.Contains(a.Definitions, sl.Conversions[i]) {
			p.retire = append(p.retire, v)
			p.conflict = p.conflict || i >= 0 && !convertible
		}
	}
	if convertible {
		for _, d := range sl.Conversions {
			if ready[d.Label] && (force || !slices.Contains(a.Definitions, d)) || !ready[d.Label] && slices.Contains(automatic, d) {
				p.render = append(p.render, d)
			}
		}
	}
	p.needed = p.needed || len(p.render) > 0
	return p, nil
}

// rebuild renders everything first and then swaps it in one transaction.
func (s *Service) rebuild(ctx context.Context, actor Actor, id AssetID, rev Revision, force bool) error {
	var a Asset
	var plan rebuildPlan
	read := func(tx ReadTx) (bool, error) {
		current, err := tx.Asset(id)
		if err != nil {
			return false, err
		}
		if current.Deleted {
			return false, ErrNotFound
		}
		// A newer source already uses the slot's recipes.
		if current.Revision != rev {
			return false, nil
		}
		if a, err = s.authorizedRevision(ctx, tx, actor, current, rev); err != nil {
			return false, err
		}
		plan, err = s.rebuildPlan(tx, a, force)
		if err == nil && plan.conflict {
			err = ErrConflict
		}
		return plan.needed, err
	}
	var needed bool
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		needed, err = read(tx)
		return err
	})
	if err != nil || !needed {
		return err
	}
	source, recipes := a, plan.render
	rendered := make([]Variation, 0, len(recipes))
	if len(recipes) > 0 {
		d, ok := s.disks[a.Disk]
		if !ok || !permits(d, a.Visibility) {
			return ErrForbidden
		}
		original, err := s.spoolSource(ctx, d.Store, a)
		if err != nil {
			return err
		}
		defer removeTemp(original)
		picture, err := s.prepareSource(ctx, original, recipes)
		if err != nil {
			return err
		}
		if picture != original {
			defer removeTemp(picture)
		}
		for _, def := range recipes {
			v, err := s.render(ctx, a, picture, def)
			if err != nil {
				return fmt.Errorf("render %s: %w", def.Label, err)
			}
			rendered = append(rendered, v)
		}
	}
	replaced := false
	err = s.repo.Update(ctx, func(tx WriteTx) error {
		store, ok := tx.(ConversionWriter)
		if !ok {
			return ErrInvalid
		}
		needed, err := read(tx)
		if err != nil {
			return err
		}
		if !needed {
			// The source was replaced, or another worker finished first.
			replaced = true
			for _, v := range rendered {
				if err = s.markGarbage(tx, source.Disk, v.Key); err != nil {
					return err
				}
			}
			return nil
		}
		if a.Key != source.Key || a.Disk != source.Disk || !slices.Equal(plan.render, recipes) {
			return ErrStale
		}
		for _, v := range plan.retire {
			if err = store.DeleteVariation(id, v.Label, rev); err != nil {
				return err
			}
			if err = s.retireObject(tx, a.Disk, v.Key); err != nil {
				return err
			}
		}
		for _, v := range rendered {
			if err = s.publishObject(tx, a.Disk, v.Key); err != nil {
				return err
			}
			if err = tx.InsertVariation(v); err != nil {
				return err
			}
		}
		snapshot, err := tx.Revision(id, rev)
		if err != nil {
			return err
		}
		a.Definitions, snapshot.Definitions = plan.definitions, slices.Clone(plan.definitions)
		if err = store.SaveRevision(snapshot); err != nil {
			return err
		}
		return tx.SaveAsset(a.Clone())
	})
	if err != nil || replaced {
		return err
	}
	for _, v := range rendered {
		s.emit(ctx, assetEvent(EventConverted, actor, a, v.Label))
	}
	return nil
}

// retireObject schedules a replaced thumbnail for removal after the grace
// period. It leaves protected and unconfirmed keys for manual review.
func (s *Service) retireObject(tx WriteTx, disk, key string) error {
	o, err := tx.Object(disk, key)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil || o.State != ObjectLive || !o.WriteConfirmed {
		return err
	}
	o.State = ObjectGarbage
	o.NotBefore = s.now().Add(s.grace)
	return tx.SaveObject(o)
}
