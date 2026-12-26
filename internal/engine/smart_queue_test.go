package engine

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func TestSmartQueuePrioritizesLocalAndRespectsStrategy(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies", "Series"}
	cfg.LibraryPriority = []string{"Movies", "Series"}
	cfg.OrderStrategy = "newest_first"

	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	now := time.Now().Unix()
	items := []db.MediaItem{
		{Key: "Series:cloud-old", RatingKey: "1", Library: "Series", Kind: "episode", Title: "Cloud Old", Status: "pending", Missing: []string{"loudness"}, AddedAt: now - 1000},
		{Key: "Movies:cloud-old", RatingKey: "2", Library: "Movies", Kind: "movie", Title: "Movie Old", Status: "pending", Missing: []string{"loudness"}, AddedAt: now - 900},
		{Key: "Movies:cloud-new", RatingKey: "3", Library: "Movies", Kind: "movie", Title: "Movie New", Status: "pending", Missing: []string{"loudness"}, AddedAt: now - 100},
		{Key: "Series:local-many", RatingKey: "4", Library: "Series", Kind: "episode", Title: "Local Many Caps", Status: "pending", Missing: []string{"loudness", "credits", "chapters"}, AddedAt: now - 500},
		{Key: "Series:local-one", RatingKey: "5", Library: "Series", Kind: "episode", Title: "Local One Cap", Status: "pending", Missing: []string{"loudness"}, AddedAt: now - 400},
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Series:local-many", "Series:local-one"} {
		if ok, err := d.AddUpload(w.rec.ID, db.UploadJob{
			ItemKey: key, Library: "Series", Path: "/media/" + key, Identity: "id-" + key, Status: "waiting_scan", Kind: "upload", Bytes: 100,
		}); !ok || err != nil {
			t.Fatalf("AddUpload(%s): ok=%v err=%v", key, ok, err)
		}
	}

	// 1. Local upload item with fewest remaining missing caps must be picked first.
	got, _, err := d.PickNextItemForClass(w.rec.ID, cfg, "scan")
	if err != nil || got == nil || got.Key != "Series:local-one" {
		t.Fatalf("pick 1 = %v (err=%v), want Series:local-one", got, err)
	}
	_ = d.MarkItemResult(w.rec.ID, "Series:local-one", "complete", 1, 0, "", nil)
	_ = d.MarkItemResult(w.rec.ID, "Series:local-many", "complete", 1, 0, "", nil)
	// Remove waiting_scan jobs so we test cloud backlog ordering.
	for _, key := range []string{"Series:local-one", "Series:local-many"} {
		jobs, _ := d.UploadsForScan(w.rec.ID, key)
		for _, j := range jobs {
			_ = d.UpdateUpload(w.rec.ID, j.ID, "uploaded", "", 0)
		}
	}

	// 2. Cloud backlog must respect LibraryPriority (Movies before Series) and OrderStrategy (newest_first).
	got, _, err = d.PickNextItemForClass(w.rec.ID, cfg, "scan")
	if err != nil || got == nil || got.Key != "Movies:cloud-new" {
		t.Fatalf("pick 2 (cloud backlog) = %v (err=%v), want Movies:cloud-new", got, err)
	}
}

func TestSmartQueuePreservesPriorityAcrossMultiCapScans(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	item := db.MediaItem{Key: "Movies:prio", RatingKey: "10", Library: "Movies", Kind: "movie", Title: "Priority Movie", Status: "pending", Missing: []string{"loudness", "credits"}}
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnqueueKeysBy(w.rec.ID, []string{item.Key}, true, "user", "manual"); err != nil {
		t.Fatal(err)
	}

	// Intermediate capability step keeps priority_pos > 0.
	if err := d.MarkItemResult(w.rec.ID, item.Key, "pending", 1, 0, "step 1 done", []string{"credits"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetItem(w.rec.ID, item.Key)
	if err != nil || got == nil || got.PriorityPos == 0 {
		t.Fatalf("intermediate MarkItemResult cleared priority_pos: %+v (err=%v)", got, err)
	}

	// Terminal state clears priority_pos.
	if err := d.MarkItemResult(w.rec.ID, item.Key, "complete", 2, 0, "", nil); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetItem(w.rec.ID, item.Key)
	if err != nil || got == nil || got.PriorityPos != 0 {
		t.Fatalf("complete MarkItemResult did not clear priority_pos: %+v (err=%v)", got, err)
	}
}

func TestSmartQueueRecheckParkedImportsPreservesAttemptsAnd24hWindow(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	item := db.MediaItem{Key: "Series:parked", RatingKey: "20", Library: "Series", Kind: "episode", Title: "Parked Ep", Status: "pending", Missing: []string{"credits"}}
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.AddUpload(w.rec.ID, db.UploadJob{
		ItemKey: item.Key, Library: "Series", Path: "/media/parked.mkv", Identity: "id-parked", Status: "waiting_scan", Kind: "upload", Bytes: 100,
	}); !ok || err != nil {
		t.Fatal(err)
	}
	if err := d.MarkItemResult(w.rec.ID, item.Key, "exhausted", 3, 0, "missing:credits", []string{"credits"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	d.AddScanHistory(db.HistoryRow{
		ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind,
		Status: "exhausted", Detail: "missing:credits", FinishedAt: now - 12*3600,
	})

	// Within 24h window: must NOT re-queue.
	if err := d.RecheckParkedImports(w.rec.ID, now); err != nil {
		t.Fatal(err)
	}
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got.Status != "exhausted" {
		t.Fatalf("rechecked too early at 12h: status=%s", got.Status)
	}

	// Past 24h window: re-queues as pending WITHOUT resetting attempts to 0.
	if err := d.RecheckParkedImports(w.rec.ID, now+13*3600); err != nil {
		t.Fatal(err)
	}
	got, _ = d.GetItem(w.rec.ID, item.Key)
	if got.Status != "pending" || got.Attempts != 3 {
		t.Fatalf("expected pending with attempts=3, got status=%s attempts=%d", got.Status, got.Attempts)
	}
}

func TestSmartQueueLocalFileOnDiskDetection(t *testing.T) {
	dir := t.TempDir()
	localFile := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(localFile, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultScannerConfig()
	cfg.Uploads = &config.UploadConfig{
		Enabled:    true,
		StagingDir: filepath.Join(dir, ".staging"),
		Mappings: []config.UploadMapping{{
			Source:       dir,
			Remote:       "gdrive",
			AnalysisMode: "required",
		}},
	}
	w, _ := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()

	localItem := &db.MediaItem{Key: "Movies:local", FileParts: []db.MediaFilePart{{Path: localFile, Size: 4}}}
	cloudItem := &db.MediaItem{Key: "Movies:cloud", FileParts: []db.MediaFilePart{{Path: filepath.Join(dir, "missing.mkv"), Size: 4}}}
	if !w.isItemLocalOnDisk(localItem, cfg) {
		t.Fatal("expected existing file under upload source to be detected as local")
	}
	if w.isItemLocalOnDisk(cloudItem, cfg) {
		t.Fatal("expected non-existent file under upload source to be treated as cloud-only")
	}
}

func TestMultiVersionCloudItemReservesTargetPartKey(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"loudness"}}
	item := db.MediaItem{
		Key: "Series:mv-1", RatingKey: "mv-1", Library: "Series", Kind: "episode", Title: "Boywatch",
		Status: "pending", Missing: []string{"loudness"},
		FileParts: []db.MediaFilePart{
			{Key: "/parts/1080p", Path: "/media/show-1080p.mkv", Size: 100},
			{Key: "/parts/4k", Path: "/media/show-4k.mkv", Size: 200},
		},
		VersionMissing: map[string][]string{
			"/parts/1080p": {},
			"/parts/4k":    {"loudness"},
		},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}

	w.processItem(&item, cfg)
	res, err := d.GetAnalysisReservation(w.rec.ID)
	if err != nil || res == nil {
		t.Fatalf("expected active reservation, got res=%v err=%v", res, err)
	}
	if res.PartKey != "/parts/4k" {
		t.Fatalf("expected reservation to bind missing part /parts/4k, got %q", res.PartKey)
	}

	// Simulate Plex completing loudness on /parts/4k.
	ad.mu.Lock()
	verified := item
	verified.Missing = nil
	verified.Status = "complete"
	verified.VersionMissing = map[string][]string{"/parts/1080p": {}, "/parts/4k": {}}
	ad.items[item.RatingKey] = &verified
	ad.mu.Unlock()

	w.finishPlexReservation(t.Context(), cfg, res, "")
	got, err := d.GetItem(w.rec.ID, item.Key)
	if err != nil || got == nil || got.Status != "complete" {
		t.Fatalf("multi-version cloud item failed after loudness completion: %+v (err=%v)", got, err)
	}
}

func TestCloudOnlyMPGExhaustsPreviewsWithoutStarvingOtherCaps(t *testing.T) {
	dir := t.TempDir()
	fake := newFakeMPG(t, "srv-1")
	cfg := config.DefaultScannerConfig()
	cfg.MaxAttempts = 3
	cfg.LibraryCapabilities = map[string][]string{"Series": {"previews", "loudness"}}
	cfg.PathMappings = []config.PathMapping{{Remote: dir, Local: dir}}
	cfg.PreviewProvider = &config.PreviewProviderConfig{
		Provider:  config.PreviewProviderMPG,
		URL:       fake.server.URL,
		Token:     "secret-mpg-tok",
		ServerID:  "srv-1",
		MediaRoot: dir,
	}

	// Case 1: Cloud-only item missing previews + loudness -> exhausts previews, stays pending for loudness.
	both := db.MediaItem{
		Key: "Series:cloud-both", RatingKey: "cb1", Library: "Series", Kind: "episode", Title: "Cloud Both",
		Status: "pending", Missing: []string{"previews", "loudness"},
		FileParts: []db.MediaFilePart{{Key: "/p/cb1", Path: filepath.Join(dir, "missing-1.mkv"), Size: 100}},
	}
	// Case 2: Cloud-only item missing ONLY previews -> parks as exhausted immediately (no 60s infinite loop).
	onlyPrev := db.MediaItem{
		Key: "Series:cloud-only", RatingKey: "co1", Library: "Series", Kind: "episode", Title: "Cloud Only",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Key: "/p/co1", Path: filepath.Join(dir, "missing-2.mkv"), Size: 100}},
	}

	ad := newCoordAdapter(both, onlyPrev)
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{both, onlyPrev}); err != nil {
		t.Fatal(err)
	}

	w.processItem(&both, cfg)
	gotBoth, _ := d.GetItem(w.rec.ID, both.Key)
	if gotBoth.Status != "pending" {
		t.Fatalf("expected item with remaining loudness to stay pending, got status=%s detail=%q", gotBoth.Status, gotBoth.LastError)
	}
	progBoth, _ := d.AnalysisProgress(w.rec.ID, both.Key, analysisVersion(&both, nil))
	if progBoth.Caps["previews"].Attempts < cfg.MaxAttempts {
		t.Fatalf("expected cloud-only previews attempts >= MaxAttempts, got %+v", progBoth.Caps["previews"])
	}

	w.processItem(&onlyPrev, cfg)
	gotOnly, _ := d.GetItem(w.rec.ID, onlyPrev.Key)
	if gotOnly.Status != "exhausted" {
		t.Fatalf("expected previews-only cloud item to park as exhausted, got status=%s", gotOnly.Status)
	}
}

func TestSubmittedPlexReservationCompletesWhenVerifiedWithoutActivity(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"deep_analysis"}}
	item := db.MediaItem{
		Key: "Series:deep-1", RatingKey: "d1", Library: "Series", Kind: "episode", Title: "Let 'er Rip",
		Status: "pending", Missing: []string{"deep_analysis"},
		FileParts: []db.MediaFilePart{{Key: "/p/d1", Path: "/media/ep.mkv", Size: 100}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	base := time.Unix(1798000000, 0)
	w.nowFn = func() time.Time { return base }
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}

	res := db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "deep-d1", Provider: "plex", Capability: "deep_analysis",
		ItemKey: item.Key, Library: item.Library, RatingKey: item.RatingKey, PartKey: "/p/d1",
		FileVersion: analysisVersion(&item, nil), Attempt: 1, Lifecycle: "submitted",
		SubmittedAt: base.Unix(), StartDeadlineAt: base.Unix() + 45,
	}
	if ok, _, err := d.ReserveAnalysisSlot(res); err != nil || !ok {
		t.Fatalf("ReserveAnalysisSlot: ok=%v err=%v", ok, err)
	}

	// Plex completed deep_analysis synchronously without emitting any /activities entry.
	ad.mu.Lock()
	done := item
	done.Missing = nil
	done.Status = "complete"
	ad.items[item.RatingKey] = &done
	ad.mu.Unlock()

	// At t+6s (well before the 45s start deadline), reconcileReservation probes metadata and completes cleanly.
	w.nowFn = func() time.Time { return base.Add(6 * time.Second) }
	w.reconcileReservation(t.Context(), cfg)

	if rem, _ := d.GetAnalysisReservation(w.rec.ID); rem != nil {
		t.Fatalf("expected reservation released on synchronous verification, still active: %+v", rem)
	}
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got == nil || got.Status != "complete" {
		t.Fatalf("expected item complete without accepted_unobserved, got %+v", got)
	}
}

func TestLocalNonUploadChapterlessFileSkipped(t *testing.T) {
	dir := t.TempDir()
	// Build a minimal valid chapterless MP4 file on local disk (no upload job).
	box := func(typ string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], body)
		return out
	}
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00isommp41"))
	mdat := box("mdat", []byte("media-payload"))
	mvhd := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[12:16], 1)
	mdhd := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhd[12:16], 1000)
	hdlr := make([]byte, 24)
	copy(hdlr[8:12], "vide")
	stsd := make([]byte, 24)
	binary.BigEndian.PutUint32(stsd[4:8], 1)
	binary.BigEndian.PutUint32(stsd[8:12], 16)
	copy(stsd[12:16], "avc1")
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 1)
	binary.BigEndian.PutUint32(stts[12:16], 1)
	stsc := make([]byte, 20)
	binary.BigEndian.PutUint32(stsc[4:8], 1)
	binary.BigEndian.PutUint32(stsc[8:12], 1)
	binary.BigEndian.PutUint32(stsc[12:16], 1)
	binary.BigEndian.PutUint32(stsc[16:20], 1)
	stsz := make([]byte, 16)
	binary.BigEndian.PutUint32(stsz[8:12], 1)
	binary.BigEndian.PutUint32(stsz[12:16], 4)
	stco := make([]byte, 12)
	binary.BigEndian.PutUint32(stco[4:8], 1)
	binary.BigEndian.PutUint32(stco[8:12], uint32(len(ftyp)+8))
	stbl := box("stbl", bytes.Join([][]byte{box("stsd", stsd), box("stts", stts), box("stsc", stsc), box("stsz", stsz), box("stco", stco)}, nil))
	mdia := box("mdia", bytes.Join([][]byte{box("mdhd", mdhd), box("hdlr", hdlr), box("minf", stbl)}, nil))
	trak := box("trak", append(box("tkhd", tkhd), mdia...))
	moov := box("moov", append(box("mvhd", mvhd), trak...))
	mp4Data := append(append(ftyp, mdat...), moov...)

	localPath := filepath.Join(dir, "chapterless.mp4")
	if err := os.WriteFile(localPath, mp4Data, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Movies": {"chapters"}}
	cfg.Uploads = &config.UploadConfig{
		Enabled:    true,
		StagingDir: filepath.Join(dir, ".staging"),
		Mappings:   []config.UploadMapping{{Source: dir, Remote: "gdrive", AnalysisMode: "required"}},
	}
	item := db.MediaItem{
		Key: "Movies:cl-1", RatingKey: "cl1", Library: "Movies", Kind: "movie", Title: "Chapterless Local",
		Status: "pending", Missing: []string{"chapters"}, HasChapterBoundaries: false,
		FileParts: []db.MediaFilePart{{Key: "/p/cl1", Path: localPath, Size: int64(len(mp4Data))}},
	}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}

	w.processItem(&item, cfg)
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got == nil || got.Status != "complete" {
		t.Fatalf("expected local non-upload chapterless MP4 to complete without Plex trigger, got %+v", got)
	}
	if len(ad.calls) != 0 {
		t.Fatalf("expected 0 Plex triggers for verified chapterless local MP4, got %v", ad.calls)
	}
}

func TestWaitingImportsBeatCloudPublicationsAndTransferRetries(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	cfg.Uploads = &config.UploadConfig{Enabled: true}
	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()
	local := makeEpisode("Series", "1", "Local", 1, 1, "10", "intro", "credits")
	cloud := makeEpisode("Series", "2", "Cloud", 1, 1, "20", "previews")
	retry := makeEpisode("Series", "3", "Retry", 1, 1, "30")
	retry.Status = "complete"
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{local, cloud, retry}); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveAnalysisProgress(w.rec.ID, cloud.Key, db.AnalysisProgress{Version: "v", Caps: map[string]db.CapabilityAttempt{"previews": {PublishedAt: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnqueueKeys(w.rec.ID, []string{cloud.Key}, true); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceArrInstanceItems(w.rec.ID, "arr", []db.ArrItem{{ExternalID: 1, Kind: "episode", PlexItemKey: cloud.Key, InQueue: true}}); err != nil {
		t.Fatal(err)
	}
	for _, j := range []db.UploadJob{{ItemKey: local.Key, Path: "/local", Identity: "a", Status: "waiting_scan"}, {ItemKey: retry.Key, Path: "/retry", Identity: "b", Status: "retry"}} {
		if ok, err := d.AddUpload(w.rec.ID, j); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	for _, class := range []string{"scan", "publication"} {
		got, _, err := d.PickNextItemForClass(w.rec.ID, cfg, class)
		if err != nil || got == nil || got.Key != local.Key {
			t.Fatal(class, got, err)
		}
	}
	if got, err := d.PickNextFittingItem(w.rec.ID, cfg, 2048); err != nil || got == nil || got.Key != local.Key {
		t.Fatal(got, err)
	}
	if err := d.SetItemHoldUntil(w.rec.ID, local.Key, time.Now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	if got, err := d.PickNextItem(w.rec.ID, cfg); err != nil || got == nil || got.Key != cloud.Key {
		t.Fatal(got, err)
	}
	cfg.EnabledLibraries = []string{}
	if got, err := d.PickNextItem(w.rec.ID, cfg); err != nil || got != nil {
		t.Fatal("empty selection ran work", got, err)
	}
}

func TestExhaustedLocalRecoveryIsBoundedAndStillRequiresEvidence(t *testing.T) {
	for _, capName := range []string{"intro", "credits"} {
		t.Run(capName, func(t *testing.T) {
			root := t.TempDir()
			item := makeEpisode("Series", "1", "Show", 1, 1, "s", capName)
			path := filepath.Join(root, "episode.mkv")
			item.FileParts[0].Path = path
			if err := os.WriteFile(path, make([]byte, 1024), 0600); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Series"}
			cfg.LibraryCapabilities = map[string][]string{"Series": {capName}}
			cfg.Uploads = &config.UploadConfig{Enabled: true, StagingDir: filepath.Join(root, ".stage"), Mappings: []config.UploadMapping{{Source: root, AnalysisMode: "required", Remote: "test"}}}
			ad := newCoordAdapter(item)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
				t.Fatal(err)
			}
			job := db.UploadJob{ItemKey: item.Key, Library: item.Library, Path: path, Identity: uploadIdentity(fi), Bytes: 1024, Status: "waiting_scan"}
			if ok, err := d.AddUpload(w.rec.ID, job); err != nil || !ok {
				t.Fatal(ok, err)
			}
			old := time.Now().Add(-25 * time.Hour).Unix()
			progress := db.AnalysisProgress{Version: analysisVersion(&item, []db.UploadJob{job}), Caps: map[string]db.CapabilityAttempt{capName: {Attempts: cfg.MaxAttempts, Requested: old}}}
			if err := d.SaveAnalysisProgress(w.rec.ID, item.Key, progress); err != nil {
				t.Fatal(err)
			}
			want := "1:credits"
			if capName == "intro" {
				want = "1:intros_force"
				fp := seasonFingerprintFromIdentities([]db.MediaItem{item}, nil)
				if err := d.UpsertSeasonBatch(db.SeasonAnalysisBatch{ServerID: w.rec.ID, Library: item.Library, SeasonKey: "s", Fingerprint: fp, ExhaustedFingerprint: fp, Exhausted: true, Attempts: cfg.MaxAttempts, LastRequestedAt: old}); err != nil {
					t.Fatal(err)
				}
			}
			w.startDeadline = 0
			w.processItem(&item, cfg)
			w.reconcileReservation(t.Context(), cfg)
			// A restart and another day must not replay the recovery request.
			again := newServerWorker(d, w.rec, ad)
			defer again.cancel()
			again.nowFn = func() time.Time { return time.Now().Add(48 * time.Hour) }
			again.processItem(&item, cfg)
			if calls := ad.triggerNames(); len(calls) != 1 || calls[0] != want {
				t.Fatal(calls)
			}
			if jobs, err := d.UploadsForScan(w.rec.ID, item.Key); err != nil || len(jobs) != 1 || jobs[0].AnalysisVerified {
				t.Fatal("unverified upload released", jobs, err)
			}
			ad.items[item.RatingKey].Missing = nil
			again.processItem(&item, cfg)
			if ready, err := d.AcquireUpload(w.rec.ID); err != nil || !ready.AnalysisVerified || ready.VerifiedPartKey != item.FileParts[0].Key {
				t.Fatal(ready, err)
			}
		})
	}
}
