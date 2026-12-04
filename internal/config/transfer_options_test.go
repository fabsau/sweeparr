package config

import "testing"

func TestRcloneOptionsCannotOverrideVerificationOrDumpSecrets(t *testing.T) {
	for _, name := range []string{"Immutable", "CheckSum", "DryRun", "MaxDelete", "DumpAuth", "DumpBodies", "LogFile", "SizeOnly", "IgnoreSize", "LocalNoCheckUpdated"} {
		if err := ValidateRcloneOptions(RcloneOptions{name: true}); err == nil {
			t.Errorf("accepted protected option %s", name)
		}
	}
	if err := ValidateRcloneOptions(RcloneOptions{"Transfers": 8, "BufferSize": "32M", "FastList": true}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUploadRules([]UploadErrorRule{{Pattern: "quota", Count: 2, WindowSeconds: 60, CooldownMinutes: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUploadRules([]UploadErrorRule{{Pattern: "quota", Count: 0, WindowSeconds: 60, CooldownMinutes: 10}}); err == nil {
		t.Fatal("accepted unbounded error rule")
	}
}
