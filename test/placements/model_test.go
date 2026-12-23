package placements_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Compare each mutation against independent per-owner placement and snapshot
// state. Keep the data set bounded for a repeatable, high-iteration stress run.
func TestPlacementModel(t *testing.T) {
	rounds := 250
	if os.Getenv("NVL_TEST_STRESS") == "1" {
		rounds = 25000
	}
	for seed := range 4 {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			rng := rand.New(rand.NewPCG(uint64(seed), 2026))
			assets := []media.Asset{uploadLogo(t, s), uploadLogo(t, s), uploadLogo(t, s)}
			names := []string{"logo.png", "logo.png", "logo.png"}
			type placement struct {
				index  int
				id     media.AttachmentID
				frozen string
			}
			states := map[media.OwnerRef]placement{}
			owners := []media.OwnerRef{website, invoice}
			for step := range rounds {
				o := owners[rng.IntN(2)]
				prev, exists := states[o]
				idx := rng.IntN(len(assets))
				op := rng.IntN(7)
				var err error
				switch op {
				case 0:
					err = s.ClearSlot(ctx, actor, o, "logo")
					delete(states, o)
				case 1:
					name := fmt.Sprintf("changed-%d.png", step)
					_, err = s.UpdateMetadata(ctx, actor, assets[idx].ID, media.MetadataPatch{Filename: &name})
					names[idx] = name
				case 2:
					if exists {
						err = s.Detach(ctx, actor, o, "logo", prev.id)
						delete(states, o)
					}
				case 3:
					if exists {
						err = s.Reorder(ctx, actor, o, "logo", []media.AttachmentID{prev.id})
					}
				default:
					if op == 4 && exists {
						idx = prev.index
					}
					pin := op == 5
					input := media.AttachInput{Owner: o, Slot: "logo", AssetID: assets[idx].ID, PinRevision: pin}
					var a media.Attachment
					if op == 4 {
						a, err = s.Attach(ctx, actor, input)
					} else {
						a, err = s.ReplaceSingle(ctx, actor, input)
					}
					if err != nil {
						t.Fatal(step, err)
					}
					next := placement{index: idx, id: a.ID}
					if exists && prev.index == idx {
						if a.ID != prev.id {
							t.Fatal("replay changed ID", step)
						}
						next.frozen = prev.frozen
					}
					if pin && next.frozen == "" {
						next.frozen = names[idx]
					}
					states[o] = next
				}
				if err != nil {
					t.Fatal(step, err)
				}
				for _, o := range owners {
					list, e := s.ListSlotMedia(ctx, actor, o, "logo")
					if e != nil {
						t.Fatal(step, e)
					}
					want, present := states[o]
					if !present {
						if len(list) != 0 {
							t.Fatal("unexpected placement", step)
						}
						continue
					}
					name := want.frozen
					if name == "" {
						name = names[want.index]
					}
					if len(list) != 1 || list[0].Attachment.ID != want.id || list[0].Asset.ID != assets[want.index].ID || list[0].Asset.Filename != name || (list[0].Attachment.PinnedRevision != 0) != (want.frozen != "") {
						t.Fatalf("step %d operation %d diverged for owner %s", step, op, o.Type)
					}
				}
			}
			t.Log("randomized steps", rounds)
		})
	}
}
