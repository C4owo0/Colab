package cache

import (
	"context"
	"testing"
	"time"

	"github.com/media-vault/backend/internal/model"
	"github.com/media-vault/backend/internal/store"
)

type stubSigner struct{}

func (stubSigner) PresignGet(key string) string { return "https://r2.test/" + key }

func TestCacheFilteringAliasesFacetsAndGroups(t *testing.T) {
	ms := store.NewDemoMemStore()
	snap, err := ms.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	c := New(stubSigner{})
	c.Replace(snap)

	// 1. Default sort: EffectiveCreatedAt DESC (m2: 2025-02-10, m1: 2024-11-18, m3: 2024-06-04)
	page := c.Query(model.MediaQuery{IncludeFacets: true})
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatalf("expected 3 demo items, got total=%d len=%d", page.Total, len(page.Items))
	}
	if page.Items[0].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa2" ||
		page.Items[1].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1" ||
		page.Items[2].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3" {
		t.Fatalf("unexpected default original-date order: %s, %s, %s", page.Items[0].ID, page.Items[1].ID, page.Items[2].ID)
	}

	// 2. Alias resolution: filtering by "lumina_alias" (alias of "studio_lumina") matches m1!
	aliasPage := c.Query(model.MediaQuery{IncludeTags: []string{"lumina_alias"}})
	if aliasPage.Total != 1 || aliasPage.Items[0].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1" {
		t.Fatalf("expected alias lookup to match m1, got total=%d", aliasPage.Total)
	}

	// 3. Multi-tag include + exclude: include "tifa_lockhart" (m1, m3), exclude "4k" (m1) -> only m3!
	combo := c.Query(model.MediaQuery{
		IncludeTags:   []string{"tifa_lockhart"},
		ExcludeTags:   []string{"4k"},
		IncludeFacets: true,
	})
	if combo.Total != 1 || combo.Items[0].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3" {
		t.Fatalf("expected only m3 after include+exclude, got %+v", combo.Items)
	}
	if combo.Facets == nil || len(combo.Facets.Kinds) != 1 || combo.Facets.Kinds[0].Key != "image" {
		t.Fatalf("facets should reflect filtered subset, got %+v", combo.Facets)
	}

	// 4. Date range filter on original date (2024 only -> m1 and m3)
	from := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2024, 12, 31, 23, 59, 59, 0, time.UTC)
	datePage := c.Query(model.MediaQuery{CreatedFrom: &from, CreatedTo: &to})
	if datePage.Total != 2 {
		t.Fatalf("expected 2 items in 2024, got %d", datePage.Total)
	}

	// 5. Watch state & rating & favorites filters
	inProg := c.Query(model.MediaQuery{WatchState: "in_progress"})
	if inProg.Total != 1 || inProg.Items[0].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1" {
		t.Fatalf("expected 1 in_progress item, got %d", inProg.Total)
	}
	highRated := c.Query(model.MediaQuery{MinRating: 5})
	if highRated.Total != 1 {
		t.Fatalf("expected 1 5-star item, got %d", highRated.Total)
	}

	// 6. Pending tag list contains m1 bedroom & m2 sakura_cg
	pending := c.ListPendingTags("", "", 50)
	if len(pending) != 2 {
		t.Fatalf("expected 2 pending tags, got %d", len(pending))
	}

	// 7. Group cards by character & artist
	chars := c.ListGroups("character")
	if len(chars) != 1 || chars[0].Name != "tifa_lockhart" || chars[0].Count != 2 {
		t.Fatalf("unexpected character groups: %+v", chars)
	}

	// 8. Deterministic seeded random sort & NULLS LAST on duration_asc
	r1 := c.Query(model.MediaQuery{Sort: "random", Seed: 42})
	r2 := c.Query(model.MediaQuery{Sort: "random", Seed: 42})
	for i := range r1.Items {
		if r1.Items[i].ID != r2.Items[i].ID {
			t.Fatalf("random sort with same seed was not deterministic")
		}
	}

	durAsc := c.Query(model.MediaQuery{Sort: "duration_asc"})
	// m2 (42s) -> m1 (184.5s) -> m3 (nil duration image MUST be last!)
	if durAsc.Items[0].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa2" ||
		durAsc.Items[1].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1" ||
		durAsc.Items[2].ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3" {
		t.Fatalf("duration_asc should place nil-duration items last, got %s, %s, %s",
			durAsc.Items[0].ID, durAsc.Items[1].ID, durAsc.Items[2].ID)
	}

	// 9. data: URLs are preserved by presign helper
	if got := c.presign("data:image/svg+xml;base64,AAAA"); got != "data:image/svg+xml;base64,AAAA" {
		t.Fatalf("expected data: URL preserved, got %q", got)
	}
}

func TestCacheHandlesCorruptAliasCycleWithoutHanging(t *testing.T) {
	a, b := int64(1), int64(2)
	snap := model.LibrarySnapshot{
		Tags: []model.Tag{
			{ID: a, Name: "alpha", Category: "general", AliasOf: &b},
			{ID: b, Name: "beta", Category: "general", AliasOf: &a},
		},
		Media: []model.MediaSummary{{ID: "m1", Kind: "image"}},
		MediaTags: []model.MediaTag{
			{MediaID: "m1", TagID: a, Status: "approved"},
		},
	}
	c := New(nil)
	c.Replace(snap) // Must terminate cleanly without infinite loop!
	p := c.Query(model.MediaQuery{IncludeTags: []string{"alpha"}})
	if p.Total != 1 {
		t.Fatalf("expected 1 item despite alias cycle, got %d", p.Total)
	}
}
