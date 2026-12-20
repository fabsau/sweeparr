package db

import (
	"testing"
	"time"
)

func TestAccountCooldownAndCursorPersistAcrossDatabaseReopen(t *testing.T) {
	d := openTestDB(t)
	var sequence int
	var name, path string
	if err := d.sql.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).Unix()
	if err := d.BlockTransferAccount("srv1", "service", "a", "upload_quota", until); err != nil {
		t.Fatal(err)
	}
	if err := d.SelectTransferAccount("srv1", "service", "pool", "b"); err != nil {
		t.Fatal(err)
	}
	if err := d.HoldTransferPool("srv1", "service", "other", "request_limit", until); err != nil {
		t.Fatal(err)
	}
	d.Close()
	var err error
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	accounts, err := d.TransferAccountStates("srv1", "service", []string{"a", "b"})
	if err != nil || accounts["a"].BlockedUntil != until || accounts["a"].Reason != "upload_quota" || accounts["a"].Failures != 1 {
		t.Fatal(accounts, err)
	}
	pool, err := d.TransferPoolState("srv1", "service", "pool")
	if err != nil || pool.Active != "b" {
		t.Fatal(pool, err)
	}
	other, err := d.TransferAccountStates("srv1", "different-service", []string{"a"})
	if err != nil || other["a"].BlockedUntil != 0 {
		t.Fatal("cooldown leaked between rclone deployments", other, err)
	}
	if err := d.BlockTransferAccount("srv1", "service", "a", "account_rate_limit", until-1); err != nil {
		t.Fatal(err)
	}
	accounts, err = d.TransferAccountStates("srv1", "service", []string{"a"})
	if err != nil || accounts["a"].BlockedUntil != until {
		t.Fatal("shorter cooldown erased existing block", accounts, err)
	}
}
