package config

import "testing"

func TestRcloneOptionsCannotOverrideVerificationOrDumpSecrets(t *testing.T) {
	for _, name := range []string{"Immutable", "CheckSum", "DryRun", "MaxDelete", "DumpAuth", "DumpBodies", "LogFile", "SizeOnly", "IgnoreSize", "LocalNoCheckUpdated", "FastList", "Inplace", "InsecureSkipVerify", "DeleteMode", "IgnoreErrors", "PasswordCommand", "Retries", "transfers", "DoesNotExist", "TPSLimit", "TPSLimitBurst", "MaxBufferMemory", "UseMmap", "ConnectTimeout", "Timeout", "MaxConnections"} {
		if err := ValidateRcloneOptions(RcloneOptions{name: true}); err == nil {
			t.Errorf("accepted protected option %s", name)
		}
	}
	if err := ValidateRcloneOptions(RcloneOptions{"Transfers": 8, "BufferSize": "32M", "UseListR": true}); err != nil {
		t.Fatal(err)
	}
	for _, options := range []RcloneOptions{{"Transfers": 0}, {"Checkers": 1.5}, {"UseListR": "true"}} {
		if err := ValidateRcloneOptions(options); err == nil {
			t.Errorf("accepted invalid or deadlocking options: %+v", options)
		}
	}

	if err := ValidateUploadRules([]UploadErrorRule{{Pattern: "quota", Count: 2, WindowSeconds: 60, CooldownMinutes: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUploadRules([]UploadErrorRule{{Pattern: "quota", Count: 0, WindowSeconds: 60, CooldownMinutes: 10}}); err == nil {
		t.Fatal("accepted unbounded error rule")
	}
}

func TestAccountAliasesAreDistinctAndCannotOverlapMoveSource(t *testing.T) {
	for _, aliases := range [][]string{{"same", "same"}, {"primary"}, {"invalid:name"}} {
		if err := validateAccountAliases("primary", aliases); err == nil {
			t.Fatal("accepted invalid account aliases", aliases)
		}
	}
	cfg := &UploadConfig{Maintenance: []UploadMaintenance{{Name: "copy", Kind: "replication", Source: UploadRemote{Remote: "source", Prefix: "Movies"}, Targets: []UploadRemote{{Remote: "backup", Prefix: "Movies", Accounts: []string{"source"}}}}}}
	if err := cfg.validateMaintenance(); err == nil {
		t.Fatal("target credential alias overlaps source")
	}
}
