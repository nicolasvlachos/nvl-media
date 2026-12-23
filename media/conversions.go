package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path"
	"slices"
	"time"

	"github.com/nicolasvlachos/nvl-media/internal/filetype"
)

func validConversion(v Conversion) bool {
	return validToken(v.Label) && v.MaxWidth > 0 && v.MaxHeight > 0 && v.MaxWidth <= 4096 && v.MaxHeight <= 4096 && (v.Format == JPEG || v.Format == PNG || v.Format == WebP || v.Format == AVIF) && (v.Fit == "" || v.Fit == FitInside || v.Fit == FitCrop) && v.Quality >= 1 && v.Quality <= 100 && (v.Set == "" || validToken(v.Set))
}

// conversionActive is checked on claim processing, publication and retry.
// A missing object is never evidence that a revision has been retired.
func conversionActive(tx ReadTx, current Asset, rev Revision) (bool, error) {
	if current.Deleted || rev < 1 || rev > current.Revision {
		return false, nil
	}
	if current.Revision == rev {
		return true, nil
	}
	return tx.HasPin(current.ID, rev)
}

func (s *Service) conversionSource(ctx context.Context, tx ReadTx, actor Actor, id AssetID, rev Revision) (Asset, error) {
	current, err := tx.Asset(id)
	if err != nil {
		return Asset{}, err
	}
	if current.Deleted {
		return Asset{}, ErrNotFound
	}
	return s.authorizedRevision(ctx, tx, actor, current, rev)
}

func (s *Service) authorizedRevision(ctx context.Context, tx ReadTx, actor Actor, current Asset, rev Revision) (Asset, error) {
	if err := s.allow(ctx, actor, ConvertAction, Target{Owner: current.Origin, Slot: current.OriginSlot, Asset: &current}); err != nil {
		return Asset{}, err
	}
	if current.Revision == rev {
		return current, nil
	}
	active, err := conversionActive(tx, current, rev)
	if err != nil {
		return Asset{}, err
	}
	if !active {
		return Asset{}, ErrStale
	}
	source, err := tx.Revision(current.ID, rev)
	if err != nil {
		return Asset{}, err
	}
	if source.ID != current.ID || source.Revision != rev || source.Deleted || source.Disk != current.Disk || source.Visibility != current.Visibility || source.Origin != current.Origin || source.OriginSlot != current.OriginSlot {
		return Asset{}, ErrConflict
	}
	if err = s.allow(ctx, actor, ConvertAction, Target{Owner: source.Origin, Slot: source.OriginSlot, Asset: &source}); err != nil {
		return Asset{}, err
	}
	return source, nil
}

// Generate creates one immutable, persisted named variation, using only the
// uploaded asset's registered origin slot. A shared asset cannot have its
// conversion definition silently changed by another consumer. Older sources
// remain eligible only while at least one attachment pins their revision.
func (s *Service) Generate(ctx context.Context, actor Actor, id AssetID, label string, expectedRevision Revision) (result Variation, resultErr error) {
	operation := "conversion"
	if s.observe != nil {
		start := time.Now()
		defer func() { s.observe.emit(start, Observation{Operation: operation, Bytes: result.Size}, resultErr) }()
	}
	if s.processor == nil || !validToken(label) || expectedRevision < 1 {
		return Variation{}, ErrInvalid
	}
	var a Asset
	var def Conversion
	var existing *Variation
	var digest string
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		a, err = s.conversionSource(ctx, tx, actor, id, expectedRevision)
		if err != nil {
			return err
		}
		found := false
		for _, v := range a.Definitions {
			if v.Label == label {
				def = v
				found = true
				break
			}
		}
		if !found || !s.convertible(a.MIME) {
			return ErrInvalid
		}
		rows, err := tx.Variations(id)
		if err != nil {
			return err
		}
		for _, v := range rows {
			if v.Label == label && v.SourceRevision == a.Revision {
				copy := v
				existing = &copy
				digest, err = variationDigest(tx, a.Disk, v.Key)
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Variation{}, err
	}
	d, ok := s.disks[a.Disk]
	if !ok || !permits(d, a.Visibility) {
		return Variation{}, ErrForbidden
	}
	if existing != nil {
		operation = "conversion.cached"
		return verifyVariation(ctx, d.Store, *existing, digest)
	}
	original, err := s.spoolSource(ctx, d.Store, a)
	if err != nil {
		return Variation{}, err
	}
	defer removeTemp(original)
	return s.convert(ctx, actor, a, original, def)
}

// generateAll makes the missing thumbnails of one job. It publishes each one
// when it is ready, so a failure costs no finished work and does not stop the
// others. A failure that can pass takes precedence over a final one.
func (s *Service) generateAll(ctx context.Context, actor Actor, id AssetID, labels []string, rev Revision) error {
	if s.processor == nil || rev < 1 {
		return ErrInvalid
	}
	var a Asset
	var recipes []Conversion
	err := s.repo.Read(ctx, func(tx ReadTx) error {
		var err error
		if a, err = s.conversionSource(ctx, tx, actor, id, rev); err != nil {
			return err
		}
		if !s.convertible(a.MIME) || !slices.ContainsFunc(a.Definitions, func(d Conversion) bool { return slices.Contains(labels, d.Label) }) {
			return ErrInvalid
		}
		recipes, err = missingRecipes(tx, a, labels)
		return err
	})
	if err != nil || len(recipes) == 0 {
		return err
	}
	d, ok := s.disks[a.Disk]
	if !ok || !permits(d, a.Visibility) {
		return ErrForbidden
	}
	original, err := s.spoolSource(ctx, d.Store, a)
	if err != nil {
		return err
	}
	defer removeTemp(original)
	source, err := s.prepareSource(ctx, original, recipes)
	if err != nil {
		return err
	}
	if source != original {
		defer removeTemp(source)
	}
	var rejected, failed error
	for _, def := range recipes {
		start := time.Now()
		v, err := s.convert(ctx, actor, a, source, def)
		if s.observe != nil {
			s.observe.emit(start, Observation{Operation: "conversion", Bytes: v.Size}, err)
		}
		switch {
		case err == nil:
		case ctx.Err() != nil, errors.Is(err, ErrStale), errors.Is(err, ErrNotFound), errors.Is(err, ErrForbidden):
			return err
		case errors.Is(err, ErrInvalid):
			rejected = fmt.Errorf("render %s: %w", def.Label, err)
		default:
			failed = fmt.Errorf("render %s: %w", def.Label, err)
		}
	}
	if failed != nil {
		return failed
	}
	return rejected
}

// convert renders one recipe from source and publishes it. It keeps the
// existing variation if another worker finished first.
func (s *Service) convert(ctx context.Context, actor Actor, a Asset, original *os.File, def Conversion) (Variation, error) {
	id, label, expectedRevision := a.ID, def.Label, a.Revision
	result, err := s.render(ctx, a, original, def)
	if err != nil {
		return Variation{}, err
	}
	var digest string
	staged := result.Key
	err = s.repo.Update(ctx, func(tx WriteTx) error {
		source, err := s.conversionSource(ctx, tx, actor, id, expectedRevision)
		if err != nil {
			return err
		}
		// A rebuild can change the recipe while this one renders.
		if source.Key != a.Key || source.Disk != a.Disk || !slices.Contains(source.Definitions, def) {
			return ErrStale
		}
		vs, err := tx.Variations(id)
		if err != nil {
			return err
		}
		for _, v := range vs {
			if v.Label == label && v.SourceRevision == expectedRevision {
				result = v
				digest, err = variationDigest(tx, a.Disk, v.Key)
				if err != nil {
					return err
				}
				return s.markGarbage(tx, a.Disk, staged)
			}
		}
		if err = s.publishObject(tx, a.Disk, result.Key); err != nil {
			return err
		}
		return tx.InsertVariation(result)
	})
	if err != nil {
		return Variation{}, fmt.Errorf("publish variation (object retained for reconciliation): %w", err)
	}
	if result.Key != staged {
		return verifyVariation(ctx, s.disks[a.Disk].Store, result, digest)
	}
	s.emit(ctx, assetEvent(EventConverted, actor, a, label))
	return result, nil
}

func removeTemp(f *os.File) {
	f.Close()
	os.Remove(f.Name())
}

// spoolSource copies and verifies the source before anything decodes it.
func (s *Service) spoolSource(ctx context.Context, store Store, a Asset) (result *os.File, err error) {
	src, err := openObject(ctx, store, a.Key)
	if err != nil {
		return nil, err
	}
	original, err := os.CreateTemp(s.tempDir, "nvl-source-*")
	if err != nil {
		_ = src.Close()
		return nil, err
	}
	defer func() {
		if result == nil {
			removeTemp(original)
		}
	}()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(original, hash), io.LimitReader(contextReader{ctx, src}, a.Size+1))
	closeErr := src.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n != a.Size || hex.EncodeToString(hash.Sum(nil)) != a.SHA256 {
		return nil, ErrConflict
	}
	return original, nil
}

// prepareSource returns original, or one picture for all recipes when the
// processor can draw it. The caller removes that file.
func (s *Service) prepareSource(ctx context.Context, original *os.File, recipes []Conversion) (*os.File, error) {
	p, ok := s.processor.(SourcePreparer)
	if !ok || len(recipes) < 2 {
		return original, nil
	}
	if _, err := original.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.tempDir, "nvl-prepared-*")
	if err != nil {
		return nil, err
	}
	ok, err = p.Prepare(ctx, original, &boundedConversionWriter{w: f, remaining: maxVariationBytes}, slices.Clone(recipes))
	if err != nil || !ok {
		removeTemp(f)
		return original, err
	}
	return f, nil
}

// render converts, checks and stages one variation without publishing it.
func (s *Service) render(ctx context.Context, a Asset, original *os.File, def Conversion) (Variation, error) {
	if _, err := original.Seek(0, io.SeekStart); err != nil {
		return Variation{}, err
	}
	f, err := os.CreateTemp(s.tempDir, "nvl-variation-*")
	if err != nil {
		return Variation{}, err
	}
	defer removeTemp(f)
	h := sha256.New()
	w, height, mime, err := s.processor.Convert(ctx, original, &boundedConversionWriter{w: io.MultiWriter(f, h), remaining: maxVariationBytes}, def)
	if err != nil {
		return Variation{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return Variation{}, err
	}
	if w < 1 || height < 1 || w > def.MaxWidth || height > def.MaxHeight || mime != "image/"+string(def.Format) || info.Size() < 1 || info.Size() > maxVariationBytes {
		return Variation{}, ErrConflict
	}
	if def.Fit == FitCrop && (w != def.MaxWidth || height != def.MaxHeight) {
		return Variation{}, ErrConflict
	}
	var header [512]byte
	nHeader, readErr := f.ReadAt(header[:], 0)
	if readErr != nil && readErr != io.EOF {
		return Variation{}, readErr
	}
	if filetype.DetectMIME(header[:nHeader]) != mime {
		return Variation{}, ErrConflict
	}
	// Check the encoded dimensions before staging any object. The standard
	// library can read these two formats without decoding the full raster.
	encoded := io.NewSectionReader(f, 0, info.Size())
	switch def.Format {
	case PNG:
		cfg, err := png.DecodeConfig(encoded)
		if err != nil || cfg.Width != w || cfg.Height != height {
			return Variation{}, ErrConflict
		}
	case JPEG:
		cfg, err := jpeg.DecodeConfig(encoded)
		if err != nil || cfg.Width != w || cfg.Height != height {
			return Variation{}, ErrConflict
		}
	}
	result := Variation{AssetID: a.ID, Label: def.Label, MIME: mime, SourceRevision: a.Revision, Size: info.Size(), Width: w, Height: height}
	if def.Placeholder {
		if result.Placeholder, err = s.placeholder(ctx, io.NewSectionReader(f, 0, info.Size()), def.Label); err != nil {
			return Variation{}, err
		}
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return Variation{}, err
	}
	name, err := uuid()
	if err != nil {
		return Variation{}, err
	}
	result.Key = path.Join(path.Dir(a.Key), "conversions", name+"."+s.types.Extension(mime))
	if err = s.stageWrite(ctx, a.Disk, result.Key, f, result.Size, mime, hex.EncodeToString(h.Sum(nil))); err != nil {
		return Variation{}, err
	}
	return result, nil
}

const maxVariationBytes = 64 << 20

// Migrated live objects may lack a digest. Never trust a non-live reservation.
func variationDigest(tx ReadTx, disk, key string) (string, error) {
	o, err := tx.Object(disk, key)
	if err != nil {
		return "", err
	}
	if !o.WriteConfirmed || o.State != ObjectLive || o.ExpectedSHA256 != "" && !validDigest(o.ExpectedSHA256) {
		return "", ErrConflict
	}
	return o.ExpectedSHA256, nil
}

// Verify the selected object outside the repository transaction.
func verifyVariation(ctx context.Context, store Store, v Variation, digest string) (Variation, error) {
	if v.Size < 1 || v.Size > maxVariationBytes {
		return Variation{}, ErrConflict
	}
	var err error
	if digest == "" {
		err = readExactObject(ctx, store, v.Key, v.Size, io.Discard)
	} else {
		err = verifyObject(ctx, store, v.Key, v.Size, digest)
	}
	if err != nil {
		return Variation{}, err
	}
	return v, nil
}

// Bound processor output during the write, not only after it returns.
type boundedConversionWriter struct {
	w         io.Writer
	remaining int64
}

func (w *boundedConversionWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, ErrLimit
	}
	n, e := w.w.Write(p)
	w.remaining -= int64(n)
	return n, e
}
