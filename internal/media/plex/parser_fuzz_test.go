package plex

import (
	"encoding/json"
	"testing"
)

func FuzzFlexStringUnmarshalJSON(f *testing.F) {
	f.Add([]byte(`"hello"`))
	f.Add([]byte(`12345`))
	f.Add([]byte(`true`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		var s flexString
		_ = json.Unmarshal(data, &s)
		_ = isFlexTruthy(s)
	})
}

func FuzzMetadataToMediaItem(f *testing.F) {
	f.Add([]byte(`{"ratingKey":"1","type":"movie","title":"Example","year":2024}`))
	f.Add([]byte(`{"ratingKey":"2","type":"episode","title":"Pilot","grandparentTitle":"Show","parentIndex":1,"index":1,"Media":[{"Part":[{"id":"10","file":"/media/show.mkv","size":1024,"duration":1800000}]}]}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		var m plexMetadata
		if err := json.Unmarshal(data, &m); err != nil {
			return
		}
		_ = m.toMediaItem("Movies")
	})
}
