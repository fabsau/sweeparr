package mpg

import (
	"encoding/json"
	"testing"
)

func FuzzDecodeMPGJob(f *testing.F) {
	f.Add([]byte(`{"id":"j1","status":"running","kind":"previews","server_id":"s1","progress":{"percent":50,"current":1,"total":2}}`))
	f.Add([]byte(`{"id":"j2","status":"completed","progress":100}`))
	f.Add([]byte(`{"id":"j3","status":"failed","config":{"webhook_paths":["/media/a.mkv"]}}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		var j Job
		if err := json.Unmarshal(data, &j); err != nil {
			return
		}
		_ = j.EffectiveServerID()
		_ = j.EffectiveKind()
		_ = j.NormalizedStatus()
		_ = j.IsTerminal()
		_ = j.AllPaths()
		_, _ = j.Timestamp()
	})
}

func FuzzDecodeMPGJobFile(f *testing.F) {
	f.Add([]byte(`{"file":"/media/a.mkv","outcome":"generated","servers":[{"id":"s1","status":"published"}]}`))
	f.Add([]byte(`{"file":"/media/a.mkv","outcome":"skipped","reason":"excluded"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		var jf JobFile
		if err := json.Unmarshal(data, &jf); err != nil {
			return
		}
		_ = jf.EffectivePath()
		_ = jf.NormalizedStatus()
		_ = jf.FailureReason()
		_, _ = jf.EvaluateForServer("s1")
	})
}
