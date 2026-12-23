package media

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

type Check struct {
	Name   string
	Passed bool
	Detail string
}

func (s *Service) Doctor(ctx context.Context, actor Actor) ([]Check, error) {
	if e := s.allow(ctx, actor, WorkerAction, Target{}); e != nil {
		return nil, e
	}
	checks := []Check{{"configuration", true, "validated at service construction"}, {"authorization", true, "explicit host policy required"}, {"scanner", s.scanner != nil, "scanner contract configured; effectiveness requires integration testing"}}
	if s.scanner == (noScanner{}) {
		checks[2].Detail = "virus scanning is turned off"
	}
	if checker, ok := s.scanner.(ScannerChecker); ok {
		err := checker.Check(ctx)
		checks = append(checks, Check{"scanner.readiness", err == nil, "scanner readiness probe"})
	}
	e := s.repo.Read(ctx, func(tx ReadTx) error {
		if _, err := tx.Catalog("", 1); err != nil {
			return err
		}
		// An empty scope matches no admitted owner but still exercises the
		// attachment projection, including the v0.3 pin snapshot column.
		if _, err := tx.Slot(OwnerRef{}, ""); err != nil {
			return err
		}
		// A missing variation still exercises the placeholder column.
		if _, err := tx.Variations("00000000-0000-0000-0000-000000000000"); err != nil {
			return err
		}
		// An empty result cannot establish that the database enforces valid
		// deadlines on future inserts or that old rows are readable.
		if schema, ok := tx.(interface{ CheckJournalSchema() error }); ok {
			if err := schema.CheckJournalSchema(); err != nil {
				return err
			}
		}
		if _, err := tx.DueObjects(time.Time{}, 1); err != nil {
			return err
		}
		if _, err := tx.DueJobs(time.Time{}, 1); err != nil {
			return err
		}
		_, err := tx.DueUploads(time.Time{}, 1)
		return err
	})
	checks = append(checks, Check{"repository", e == nil, "read and required schema check"})
	keys := make([]string, 0, len(s.disks))
	for k := range s.disks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, name := range keys {
		d := s.disks[name]
		checks = append(checks, Check{"disk." + name, !d.AllowPrivate || d.PhysicallyPrivate, "physical privacy is host asserted; verify provider configuration"})
		if checker, ok := underlyingStore(d.Store).(StorageChecker); ok {
			e := checker.Check(ctx)
			checks = append(checks, Check{"storage." + name, e == nil, "non-mutating storage readiness"})
		}
	}
	if checker, ok := s.processor.(FormatChecker); ok {
		for _, format := range s.conversionFormats() {
			err := checker.CheckFormat(ctx, format)
			detail := "codec round-trip passed"
			if err != nil {
				detail = "codec round-trip failed, check the worker executable, policy and delegates"
			}
			checks = append(checks, Check{"processor." + string(format), err == nil, detail})
		}
	}
	if checker, ok := s.processor.(SourceChecker); ok {
		for _, mime := range s.previewSources() {
			err := checker.CheckSource(ctx, mime)
			detail := "sample thumbnail passed"
			if err != nil {
				detail = "sample thumbnail failed, check the worker executable and its codecs"
			}
			checks = append(checks, Check{"processor." + mime, err == nil, detail})
		}
	}
	return checks, nil
}

// inputOnly reports formats that no recipe can produce. A sample checks them,
// not a round trip.
func inputOnly(mime string) bool {
	return !isImage(mime) || !slices.Contains([]ImageFormat{JPEG, PNG, WebP, AVIF}, ImageFormat(strings.TrimPrefix(mime, "image/")))
}

// previewSources lists configured types that are converted but never written.
func (s *Service) previewSources() []string {
	var out []string
	for _, slots := range s.slots {
		for _, slot := range slots {
			for _, mime := range slot.MIMEs {
				if len(slot.Conversions) > 0 && inputOnly(mime) && s.convertible(mime) && !slices.Contains(out, mime) {
					out = append(out, mime)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) conversionFormats() []ImageFormat {
	seen := make(map[ImageFormat]bool)
	for _, slots := range s.slots {
		for _, slot := range slots {
			if len(slot.Conversions) == 0 {
				continue
			}
			for _, mime := range slot.MIMEs {
				if !inputOnly(mime) {
					seen[ImageFormat(strings.TrimPrefix(mime, "image/"))] = true
				}
			}
			for _, recipe := range slot.Conversions {
				seen[recipe.Format] = true
				if recipe.Placeholder {
					seen[JPEG] = true
				}
			}
		}
	}
	formats := make([]ImageFormat, 0, len(seen))
	for format := range seen {
		formats = append(formats, format)
	}
	sort.Slice(formats, func(i, j int) bool { return formats[i] < formats[j] })
	return formats
}
