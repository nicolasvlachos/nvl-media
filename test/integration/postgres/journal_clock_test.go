package integration_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func TestJournalClock(t *testing.T) {
	for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(plan, func(t *testing.T) {
			ctx, cfg := isolatedPostgres(t)
			cfg.RuntimeParams["plan_cache_mode"] = plan
			cfg.RuntimeParams["TimeZone"] = "Asia/Kathmandu"
			a, b := stdlib.OpenDB(*cfg), stdlib.OpenDB(*cfg)
			defer a.Close()
			defer b.Close()
			m, p, q := memory.New(), postgres.New(a), postgres.New(b)
			must(t, p.Migrate(ctx))
			start := time.Date(1969, 12, 31, 23, 59, 59, 999999000, time.UTC)
			loc := time.FixedZone("west", -9*3600-1800)
			for _, repo := range []media.Repository{m, p} {
				must(t, repo.Update(ctx, func(tx media.WriteTx) error {
					for i := range 1000 {
						for j, disk := range []string{"z", "a"} {
							when := start.Add(time.Duration(i)).In(loc)
							v := media.ObjectRecord{Disk: disk, Key: fmt.Sprintf("k%04d", 999-i), CreatedAt: start.Add(-time.Hour), NotBefore: when, WriteConfirmed: true, State: media.ObjectStaging}
							if j == 1 {
								v.NotBefore = when.Add(10 * time.Second)
							}
							if err := tx.InsertObject(v); err != nil {
								return err
							}
							if j == 1 {
								v.NotBefore = when
								if err := tx.SaveObject(v); err != nil {
									return err
								}
							}
						}
					}
					return nil
				}))
			}
			must(t, q.Migrate(ctx))
			for begin := 0; begin < 1000; begin += 50 {
				t.Run(fmt.Sprintf("readback-%03d", begin), func(t *testing.T) {
					must(t, q.Read(ctx, func(tx media.ReadTx) error {
						for i := begin; i < begin+50; i++ {
							for _, d := range []string{"z", "a"} {
								got, err := tx.Object(d, fmt.Sprintf("k%04d", 999-i))
								if err != nil {
									return err
								}
								if !got.NotBefore.Equal(start.Add(time.Duration(i))) {
									return fmt.Errorf("changed remainder %d", i)
								}
							}
						}
						return nil
					}))
				})
			}
			for _, delta := range []int{-1, 0, 1, 7, 49, 50, 100, 250, 499, 500, 501, 749, 750, 899, 997, 998, 999, 1000, 1001} {
				for _, limit := range []int{0, 1, 2, 3, 7, 81, 501, 999, 1000, 2000} {
					t.Run(fmt.Sprintf("ns%+d/n%d", delta, limit), func(t *testing.T) {
						at := start.Add(time.Duration(delta)).In(loc)
						collect := func(r media.Repository) []string {
							var out []string
							must(t, r.Read(ctx, func(tx media.ReadTx) error {
								rows, err := tx.DueObjects(at, limit)
								if err != nil {
									return err
								}
								for i, v := range rows {
									if v.NotBefore.After(at) || !v.NotBefore.Equal(start.Add(time.Duration(i/2))) || v.Disk != []string{"a", "z"}[i%2] {
										return fmt.Errorf("incorrect row %d", i)
									}
									out = append(out, v.Disk+"/"+v.Key)
								}
								return nil
							}))
							return out
						}
						got := collect(q)
						if len(got) != min(limit, 2000, (delta+1)*2) || !slices.Equal(got, collect(m)) {
							t.Fatalf("unexpected selection at %d, count %d", delta, len(got))
						}
					})
				}
			}
		})
	}
}
