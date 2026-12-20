package db

import (
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

func TestArrStoreAndOverviewEnrichment(t *testing.T) {
	database, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	srv := ServerRecord{
		ID:        "srv1",
		Name:      "Plex",
		Kind:      "plex",
		URL:       "http://plex:32400",
		Config:    config.DefaultScannerConfig(),
		Enabled:   true,
		CreatedAt: time.Now().Unix(),
	}
	if err := database.UpsertServer(srv); err != nil {
		t.Fatalf("upsert server: %v", err)
	}
	if err := database.UpsertItems("srv1", []MediaItem{
		{Key: "101", RatingKey: "101", Library: "Movies", Kind: "movie", Title: "Dune", Collection: "Sci-Fi", Status: "complete", Parts: []string{"/media/movies/Dune/Dune.mkv"}},
		{Key: "102", RatingKey: "102", Library: "Movies", Kind: "movie", Title: "Arrival", Collection: "Sci-Fi", Status: "pending", Missing: []string{"chapters"}, Parts: []string{"/media/movies/Arrival/Arrival.mkv"}},
		{Key: "103", RatingKey: "103", Library: "Movies", Kind: "movie", Title: "Unlinked Indie", Status: "complete", Parts: []string{"/media/movies/Indie/Indie.mkv"}},
	}); err != nil {
		t.Fatalf("upsert items: %v", err)
	}

	arrItems := []ArrItem{
		{
			ServerID: "srv1", InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 1, Kind: "movie",
			Library: "Movies", Title: "Dune", Monitored: true, HasFile: true, Released: true,
			PlexItemKey: "101", QualityProfile: "UHD-2160p", QualityName: "Remux-2160p", UpgradeAllowed: true,
			CustomFormatScore: 1850, CutoffFormatScore: 1500, QualityCutoffMet: true, ScoreCutoffMet: true, CutoffMet: true,
			CustomFormats: []string{"DV HDR10", "TrueHD Atmos"},
		},
		{
			ServerID: "srv1", InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 2, Kind: "movie",
			Library: "Movies", Title: "Arrival", Monitored: true, HasFile: true, Released: true,
			PlexItemKey: "102", QualityProfile: "UHD-2160p", QualityName: "WEBDL-1080p", UpgradeAllowed: true,
			CustomFormatScore: 600, CutoffFormatScore: 1500, QualityCutoffMet: false, ScoreCutoffMet: false, CutoffMet: false,
			CustomFormats: []string{"DD+"},
		},
		{
			ServerID: "srv1", InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: 3, Kind: "movie",
			Library: "Movies", Title: "Blade Runner 2049", Monitored: true, HasFile: false, Released: true,
			QualityProfile: "UHD-2160p", UpgradeAllowed: true, CutoffFormatScore: 1500, CutoffMet: false,
		},
	}
	if err := database.ReplaceArrInstanceItems("srv1", "Radarr", arrItems); err != nil {
		t.Fatalf("replace arr items: %v", err)
	}

	// Overview items: arr_status filtering + score sorting
	page, err := database.QueryItems(ItemQuery{ServerID: "srv1", ArrStatus: "cutoff_unmet", Sort: "score_asc"})
	if err != nil {
		t.Fatalf("query items: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Title != "Arrival" {
		t.Fatalf("expected Arrival for cutoff_unmet, got %+v", page.Items)
	}
	if page.Items[0].Arr == nil || page.Items[0].Arr.CustomFormatScore != 600 || page.Items[0].Arr.CutoffFormatScore != 1500 || page.Items[0].Arr.CutoffMet {
		t.Fatalf("unexpected Arr state on Arrival: %+v", page.Items[0].Arr)
	}

	// Unlinked filter
	unlinked, err := database.QueryItems(ItemQuery{ServerID: "srv1", ArrStatus: "unlinked"})
	if err != nil || unlinked.Total != 1 || unlinked.Items[0].Title != "Unlinked Indie" {
		t.Fatalf("expected Unlinked Indie, got %+v %v", unlinked, err)
	}

	// Grouped view carries GroupArrState
	groups, err := database.QueryGroups(ItemQuery{ServerID: "srv1"})
	if err != nil {
		t.Fatalf("query groups: %v", err)
	}
	var sciFi *GroupRow
	for i := range groups.Groups {
		if groups.Groups[i].GroupTitle == "Sci-Fi" {
			sciFi = &groups.Groups[i]
		}
	}
	if sciFi == nil || sciFi.Arr == nil || sciFi.Arr.Present != 2 || sciFi.Arr.CutoffMet != 1 || sciFi.Arr.Unmet != 1 {
		t.Fatalf("unexpected Sci-Fi group arr summary: %+v", sciFi)
	}

	// WalkItems (used for exports) includes Arr enrichment
	walkedWithArr := 0
	if err := database.WalkItems(ItemQuery{ServerID: "srv1", Sort: "score_desc"}, func(it MediaItem) error {
		if it.Arr != nil {
			walkedWithArr++
		}
		return nil
	}); err != nil || walkedWithArr != 2 {
		t.Fatalf("expected 2 walked items with Arr, got %d err=%v", walkedWithArr, err)
	}

	// Missing query & bulk IDs
	missing, err := database.QueryArrItems(ArrItemQuery{ServerID: "srv1", Mode: "missing"})
	if err != nil || missing.Total != 1 || missing.Items[0].Title != "Blade Runner 2049" {
		t.Fatalf("expected Blade Runner 2049 missing, got %+v %v", missing, err)
	}
	ids, err := database.QueryArrItemIDs(ArrItemQuery{ServerID: "srv1", Mode: "cutoff"}, 100)
	if err != nil || len(ids) != 1 || ids[0].ExternalID != 2 {
		t.Fatalf("expected cutoff ID 2, got %+v %v", ids, err)
	}

	// Queue membership exclusion from hunt candidates
	if err := database.SetArrQueueMembership("srv1", "Radarr", []int64{3}); err != nil {
		t.Fatalf("SetArrQueueMembership: %v", err)
	}
	now := time.Now().Unix()
	cands, err := database.PickHuntCandidates("srv1", "Radarr", "missing", true, true, now-3600, 0, 5)
	if err != nil || len(cands) != 0 {
		t.Fatalf("expected in-queue item excluded from hunt candidates, got %d %v", len(cands), err)
	}
	_ = database.SetArrQueueMembership("srv1", "Radarr", nil)

	// Round-robin hunt selection preserves last_searched_at across resync
	if err := database.MarkArrItemSearched("srv1", "Radarr", "movie", 3, "hunt_missing", now); err != nil {
		t.Fatalf("mark searched: %v", err)
	}
	if err := database.ReplaceArrInstanceItems("srv1", "Radarr", arrItems); err != nil {
		t.Fatalf("resync arr items: %v", err)
	}
	cands, err = database.PickHuntCandidates("srv1", "Radarr", "missing", true, true, now-3600, 0, 5)
	if err != nil || len(cands) != 0 {
		t.Fatalf("expected cooldown to skip recently searched item, got %d", len(cands))
	}

	// Strikes upsert, reset, prune
	if err := database.UpsertArrQueueStrike(ArrQueueStrike{
		ServerID: "srv1", InstanceName: "Radarr", InstanceKind: "radarr", QueueID: 55, DownloadID: "dl-55",
		Title: "Blade.Runner.2049.mkv", StalledStrikes: 2, LastStrikeKind: "stalled", LastStrikeReason: "No progress",
		FirstSeenAt: now, LastCheckedAt: now,
	}); err != nil {
		t.Fatalf("upsert strike: %v", err)
	}
	counts := database.GetArrCounts("srv1")
	if counts.Total != 3 || counts.Present != 2 || counts.Missing != 1 || counts.CutoffMet != 1 || counts.CutoffUnmet != 1 || counts.Strikes != 1 {
		t.Fatalf("unexpected arr counts: %+v", counts)
	}
	if err := database.ResetArrQueueStrikes("srv1", "Radarr", "dl-55"); err != nil {
		t.Fatalf("reset strikes: %v", err)
	}
	if got := database.GetArrCounts("srv1"); got.Strikes != 0 || got.QueueTotal != 1 {
		t.Fatalf("expected strikes reset to 0 while keeping queue row, got %+v", got)
	}
	if err := database.PruneArrQueueStrikes("srv1", "Radarr", nil); err != nil {
		t.Fatalf("prune strikes: %v", err)
	}
	if got := database.GetArrCounts("srv1"); got.QueueTotal != 0 {
		t.Fatalf("expected pruned queue empty, got %+v", got)
	}

	// Actions history query & clear
	database.AddArrAction(ArrAction{ServerID: "srv1", InstanceName: "Radarr", InstanceKind: "radarr", ActionType: "hunt_missing", Title: "Blade Runner 2049", Status: "complete", Actor: "admin"})
	actions, err := database.QueryArrActions(ArrActionQuery{ServerID: "srv1", ActionType: "hunt_missing"})
	if err != nil || actions.Total != 1 {
		t.Fatalf("expected 1 action, got %+v %v", actions, err)
	}
	if err := database.ClearArrActions("srv1"); err != nil {
		t.Fatalf("clear actions: %v", err)
	}
	if got := database.GetArrCounts("srv1"); got.Actions != 0 {
		t.Fatalf("expected 0 actions after clear, got %d", got.Actions)
	}

	// Instance pruning removes obsolete instances cleanly
	if err := database.PruneRemovedArrInstances("srv1", []string{"Sonarr"}); err != nil {
		t.Fatalf("prune removed instances: %v", err)
	}
	if got := database.GetArrCounts("srv1"); got.Total != 0 {
		t.Fatalf("expected Radarr pruned when only Sonarr active, got %+v", got)
	}
}
