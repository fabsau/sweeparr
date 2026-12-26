package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func (c *Client) Sessions(ctx context.Context) ([]media.SessionInfo, error) {
	var raw struct {
		MediaContainer struct {
			Metadata []struct {
				RatingKey        string `json:"ratingKey"`
				Title            string `json:"title"`
				GrandparentTitle string `json:"grandparentTitle"`
				ParentTitle      string `json:"parentTitle"`
				ParentIndex      int    `json:"parentIndex"`
				Index            int    `json:"index"`
				Year             int    `json:"year"`
				Type             string `json:"type"`
				Duration         int64  `json:"duration"`
				ViewOffset       int64  `json:"viewOffset"`
				Thumb            string `json:"thumb"`
				ParentThumb      string `json:"parentThumb"`
				GrandparentThumb string `json:"grandparentThumb"`
				User             struct {
					Title string `json:"title"`
				} `json:"User"`
				Player struct {
					Title    string `json:"title"`
					Platform string `json:"platform"`
					Product  string `json:"product"`
					State    string `json:"state"`
					Address  string `json:"address"`
					Local    bool   `json:"local"`
				} `json:"Player"`
				Session struct {
					Bandwidth int    `json:"bandwidth"`
					Location  string `json:"location"`
				} `json:"Session"`
				TranscodeSession *struct {
					VideoDecision string `json:"videoDecision"`
					AudioDecision string `json:"audioDecision"`
				} `json:"TranscodeSession"`
				Media []struct {
					VideoResolution string `json:"videoResolution"`
					VideoCodec      string `json:"videoCodec"`
					AudioCodec      string `json:"audioCodec"`
					AudioChannels   int    `json:"audioChannels"`
					Bitrate         int    `json:"bitrate"`
				} `json:"Media"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/status/sessions", &raw); err != nil {
		return nil, err
	}
	out := make([]media.SessionInfo, 0, len(raw.MediaContainer.Metadata))
	for _, it := range raw.MediaContainer.Metadata {
		title := it.Title
		if it.GrandparentTitle != "" {
			title = it.GrandparentTitle + " — " + it.Title
		}
		vDec, aDec := "direct play", "direct play"
		isTrans := false
		if it.TranscodeSession != nil {
			vDec = strings.ToLower(it.TranscodeSession.VideoDecision)
			aDec = strings.ToLower(it.TranscodeSession.AudioDecision)
			if vDec == "" {
				vDec = "copy"
			}
			if aDec == "" {
				aDec = "copy"
			}
			isTrans = vDec == "transcode" || aDec == "transcode"
		}
		var mRes, mVCodec, mACodec string
		var mAChan, mBit int
		if len(it.Media) > 0 {
			mRes = it.Media[0].VideoResolution
			mVCodec = it.Media[0].VideoCodec
			mACodec = it.Media[0].AudioCodec
			mAChan = it.Media[0].AudioChannels
			mBit = it.Media[0].Bitrate
		}
		pct := 0.0
		if it.Duration > 0 {
			pct = float64(it.ViewOffset) / float64(it.Duration) * 100.0
		}
		thumb := it.Thumb
		if thumb == "" {
			thumb = it.ParentThumb
		}
		if thumb == "" {
			thumb = it.GrandparentThumb
		}
		if !strings.HasPrefix(thumb, "/library/metadata/") {
			thumb = ""
		}
		loc := it.Session.Location
		if loc == "" {
			if it.Player.Local {
				loc = "lan"
			} else {
				loc = "wan"
			}
		}
		user := it.User.Title
		if user == "" {
			user = "Unknown"
		}
		state := it.Player.State
		if state == "" {
			state = "playing"
		}
		out = append(out, media.SessionInfo{
			RatingKey:       it.RatingKey,
			User:            user,
			Title:           title,
			RawTitle:        it.Title,
			Grandparent:     it.GrandparentTitle,
			Parent:          it.ParentTitle,
			ParentIndex:     it.ParentIndex,
			Index:           it.Index,
			Year:            it.Year,
			Kind:            it.Type,
			Player:          it.Player.Title,
			Platform:        it.Player.Platform,
			Product:         it.Player.Product,
			Address:         it.Player.Address,
			Local:           it.Player.Local,
			Location:        loc,
			BandwidthKbps:   it.Session.Bandwidth,
			State:           state,
			Transcoding:     isTrans,
			VideoDecision:   vDec,
			AudioDecision:   aDec,
			VideoResolution: mRes,
			VideoCodec:      mVCodec,
			AudioCodec:      mACodec,
			AudioChannels:   mAChan,
			BitrateKbps:     mBit,
			DurationMs:      it.Duration,
			ViewOffsetMs:    it.ViewOffset,
			ProgressPct:     pct,
			ThumbPath:       thumb,
		})
	}
	return out, nil
}

func valOrUnset(v string) string {
	if v == "" {
		return "unset"
	}
	return v
}

func boolStatus(ok bool) string {
	if ok {
		return "ok"
	}
	return "warn"
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*f = flexString(str)
		return nil
	}
	*f = flexString(s)
	return nil
}

type plexMediaEntry struct {
	ID               int        `json:"id"`
	Duration         int64      `json:"duration"`
	HasVoiceActivity flexString `json:"hasVoiceActivity"`
	Part             []struct {
		ID                  int        `json:"id"`
		Key                 string     `json:"key"`
		File                string     `json:"file"`
		Size                int64      `json:"size"`
		Duration            int64      `json:"duration"`
		Indexes             flexString `json:"indexes"`
		DeepAnalysisVersion flexString `json:"deepAnalysisVersion"`
		RequiredBandwidths  flexString `json:"requiredBandwidths"`
		Stream              []struct {
			StreamType              int        `json:"streamType"`
			Loudness                flexString `json:"loudness"`
			LoudnessAnalysisVersion flexString `json:"loudnessAnalysisVersion"`
			Gain                    flexString `json:"gain"`
			GainOffset              flexString `json:"gainOffset"`
			Peak                    flexString `json:"peak"`
			LRA                     flexString `json:"lra"`
			HasVoiceActivity        flexString `json:"hasVoiceActivity"`
			RequiredBandwidths      flexString `json:"requiredBandwidths"`
			MusicAnalysis           flexString `json:"musicAnalysis"`
		} `json:"Stream"`
	} `json:"Part"`
}

type plexChapterEntry struct {
	ID     int        `json:"id"`
	Index  int        `json:"index"`
	Filter flexString `json:"filter"`
	Thumb  flexString `json:"thumb"`
}

type plexMetadata struct {
	ParentRatingKey         flexString `json:"parentRatingKey"`
	RatingKey               flexString `json:"ratingKey"`
	Type                    string     `json:"type"`
	Title                   string     `json:"title"`
	Year                    int        `json:"year"`
	GrandparentTitle        string     `json:"grandparentTitle"`
	ParentTitle             string     `json:"parentTitle"`
	ParentIndex             int        `json:"parentIndex"`
	Index                   int        `json:"index"`
	Duration                int64      `json:"duration"`
	AddedAt                 int64      `json:"addedAt"`
	ChapterSource           flexString `json:"chapterSource"`
	LoudnessAnalysisVersion flexString `json:"loudnessAnalysisVersion"`
	MusicAnalysisVersion    flexString `json:"musicAnalysisVersion"`
	ChannelIdentifier       flexString `json:"channelIdentifier"`
	ChannelTitle            string     `json:"channelTitle"`
	ChannelID               flexString `json:"channelID"`
	Live                    flexString `json:"live"`
	Collection              []struct {
		Tag string `json:"tag"`
	} `json:"Collection"`
	Media  []plexMediaEntry `json:"Media"`
	Marker []struct {
		Type            string `json:"type"`
		StartTimeOffset *int64 `json:"startTimeOffset"`
		EndTimeOffset   *int64 `json:"endTimeOffset"`
	} `json:"Marker"`
	Chapter []plexChapterEntry `json:"Chapter"`
}

func isFlexTruthy(v flexString) bool {
	s := strings.ToLower(strings.TrimSpace(string(v)))
	return s == "1" || s == "true"
}

func (m plexMetadata) toMediaItem(library string) db.MediaItem {
	var totalBytes int64
	var parts []string
	var fileParts []db.MediaFilePart
	loudOK := m.LoudnessAnalysisVersion != ""
	sonicOK := m.MusicAnalysisVersion != ""
	voiceOK := false
	partCount := 0
	prevParts := 0
	deepParts := 0
	hasStreams := false
	hasAudio := false
	hasVideo := false

	for _, med := range m.Media {
		if isFlexTruthy(med.HasVoiceActivity) {
			voiceOK = true
		}
		for _, p := range med.Part {
			partCount++
			totalBytes += p.Size
			fileParts = append(fileParts, db.MediaFilePart{Path: p.File, Key: p.Key, Size: p.Size})
			if p.Key != "" {
				parts = append(parts, p.Key)
			} else if p.ID > 0 {
				parts = append(parts, strconv.Itoa(p.ID))
			}
			if p.Indexes == "sd" {
				prevParts++
			}
			partDeepOK := p.DeepAnalysisVersion != "" || p.RequiredBandwidths != ""
			partHasVideo := false
			partHasAudio := false
			for _, st := range p.Stream {
				hasStreams = true
				switch st.StreamType {
				case 1:
					hasVideo = true
					partHasVideo = true
					if st.RequiredBandwidths != "" {
						partDeepOK = true
					}
				case 2:
					hasAudio = true
					partHasAudio = true
					if st.Loudness != "" || st.Gain != "" || st.GainOffset != "" || st.Peak != "" || st.LRA != "" || st.LoudnessAnalysisVersion != "" {
						loudOK = true
					}
					if isFlexTruthy(st.HasVoiceActivity) {
						voiceOK = true
					}
					if st.MusicAnalysis != "" {
						sonicOK = true
					}
				}
			}
			if partDeepOK || (m.Type == "track" && partHasAudio && !partHasVideo) {
				deepParts++
			}
		}
	}
	prevOK := partCount > 0 && prevParts == partCount
	deepOK := partCount > 0 && deepParts == partCount
	_ = hasStreams
	// Only credible video/audio stream presence can exempt missing audio/video
	// capabilities; subtitle-only or untyped streams never satisfy media checks.
	// An episode or movie reporting only audio streams must NOT satisfy video
	// preview/deep_analysis requirements (only tracks are legitimately audio-only).
	if hasVideo && !hasAudio {
		loudOK = true
		voiceOK = true
	}
	if m.Type == "track" && hasAudio && !hasVideo {
		deepOK = true
		prevOK = true
	}

	// Determine the strictest positive duration across metadata, media, and part
	// entries. Absent duration (<= 0) is conservative and rejects marker offsets.
	durationMs := m.Duration
	for _, med := range m.Media {
		if med.Duration > 0 && (durationMs <= 0 || med.Duration < durationMs) {
			durationMs = med.Duration
		}
		for _, p := range med.Part {
			if p.Duration > 0 && (durationMs <= 0 || p.Duration < durationMs) {
				durationMs = p.Duration
			}
		}
	}
	// Tolerate small container/frame rounding (up to 500ms) while rejecting gross overruns.
	const markerRoundingToleranceMs = 500
	validMarker := func(start, end *int64) bool {
		if start == nil || end == nil || durationMs <= 0 {
			return false
		}
		s, e := *start, *end
		if s < 0 || e <= s {
			return false
		}
		if s >= durationMs || e > durationMs+markerRoundingToleranceMs {
			return false
		}
		return true
	}
	var invalidMarkers []string
	introOK, creditsOK, adsOK := false, false, false
	for _, mk := range m.Marker {
		if !validMarker(mk.StartTimeOffset, mk.EndTimeOffset) {
			typ := mk.Type
			if typ == "ad" || typ == "commercial" {
				typ = "ads"
			}
			invalidMarkers = append(invalidMarkers, typ)
			continue
		}
		switch mk.Type {
		case "intro":
			introOK = true
		case "credits":
			creditsOK = true
		case "commercial", "ad":
			adsOK = true
		}
	}
	// A filter hint or chapterSource alone never proves chapter thumbnails exist.
	// In bulk parsing, require explicit thumb paths on every chapter; InspectItem
	// verifies actual image availability for both explicit and filter-only entries.
	chapOK := false
	if len(m.Chapter) > 0 {
		chapOK = true
		for _, ch := range m.Chapter {
			if strings.TrimSpace(string(ch.Thumb)) == "" {
				chapOK = false
				break
			}
		}
	}
	var missing []string
	if !loudOK {
		missing = append(missing, "loudness")
	}
	if m.Type == "movie" || m.Type == "episode" {
		if !voiceOK {
			missing = append(missing, "voice")
		}
		if !chapOK {
			missing = append(missing, "chapters")
		}
		if m.Type == "episode" && !introOK {
			missing = append(missing, "intro")
		}
		if !creditsOK {
			missing = append(missing, "credits")
		}
		if !adsOK {
			missing = append(missing, "ads")
		}
		if !prevOK {
			missing = append(missing, "previews")
		}
		if !deepOK {
			missing = append(missing, "deep_analysis")
		}
	} else if m.Type == "track" {
		if !sonicOK {
			missing = append(missing, "sonic")
		}
	}
	status := "complete"
	if len(missing) > 0 {
		status = "pending"
	}
	collection := ""
	if len(m.Collection) > 0 {
		collection = strings.TrimSpace(m.Collection[0].Tag)
	}
	isDVR := m.ChannelIdentifier != "" || strings.TrimSpace(m.ChannelTitle) != "" || m.ChannelID != "" || isFlexTruthy(m.Live)
	return db.MediaItem{
		InvalidMarkers:       invalidMarkers,
		SeasonKey:            string(m.ParentRatingKey),
		HasChapterBoundaries: len(m.Chapter) > 0,
		Key:                  library + ":" + string(m.RatingKey),
		RatingKey:            string(m.RatingKey),
		Library:              library,
		Kind:                 m.Type,
		Title:                m.Title,
		Year:                 m.Year,
		GrandparentTitle:     m.GrandparentTitle,
		ParentTitle:          m.ParentTitle,
		Collection:           collection,
		IsDVR:                isDVR,
		ParentIndex:          m.ParentIndex,
		ItemIndex:            m.Index,
		Bytes:                totalBytes,
		Parts:                parts,
		FileParts:            fileParts,
		Missing:              missing,
		Status:               status,
		AddedAt:              m.AddedAt,
	}
}
