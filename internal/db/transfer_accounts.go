package db

import (
	"database/sql"
	"strings"
	"time"
)

type TransferAccount struct {
	Remote       string `json:"remote"`
	BlockedUntil int64  `json:"blocked_until"`
	Reason       string `json:"reason"`
	Failures     int    `json:"failures"`
	UpdatedAt    int64  `json:"updated_at"`
}

type TransferAccountPool struct {
	Active       string `json:"active"`
	BlockedUntil int64  `json:"blocked_until"`
	Reason       string `json:"reason"`
}

func (d *DB) TransferAccountStates(serverID, service string, remotes []string) (map[string]TransferAccount, error) {
	result := map[string]TransferAccount{}
	if len(remotes) == 0 {
		return result, nil
	}
	marks := make([]string, len(remotes))
	args := []any{serverID, service}
	for i, remote := range remotes {
		marks[i] = "?"
		args = append(args, remote)
		result[remote] = TransferAccount{Remote: remote}
	}
	rows, err := d.sql.Query(`SELECT remote,blocked_until,reason,failures,updated_at FROM transfer_accounts WHERE server_id=? AND service_key=? AND remote IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var account TransferAccount
		if err := rows.Scan(&account.Remote, &account.BlockedUntil, &account.Reason, &account.Failures, &account.UpdatedAt); err != nil {
			return nil, err
		}
		result[account.Remote] = account
	}
	return result, rows.Err()
}

func (d *DB) TransferPoolState(serverID, service, pool string) (TransferAccountPool, error) {
	var state TransferAccountPool
	err := d.sql.QueryRow(`SELECT active_remote,blocked_until,reason FROM transfer_account_pools WHERE server_id=? AND service_key=? AND pool_key=?`, serverID, service, pool).Scan(&state.Active, &state.BlockedUntil, &state.Reason)
	if err == sql.ErrNoRows {
		err = nil
	}
	return state, err
}

func (d *DB) SelectTransferAccount(serverID, service, pool, remote string) error {
	_, err := d.sql.Exec(`INSERT INTO transfer_account_pools(server_id,service_key,pool_key,active_remote,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(server_id,service_key,pool_key) DO UPDATE SET active_remote=excluded.active_remote,updated_at=excluded.updated_at`, serverID, service, pool, remote, time.Now().Unix())
	return err
}

func (d *DB) BlockTransferAccount(serverID, service, remote, reason string, until int64) error {
	_, err := d.sql.Exec(`INSERT INTO transfer_accounts(server_id,service_key,remote,blocked_until,reason,failures,updated_at) VALUES(?,?,?,?,?,1,?) ON CONFLICT(server_id,service_key,remote) DO UPDATE SET blocked_until=MAX(blocked_until,excluded.blocked_until),reason=CASE WHEN excluded.blocked_until>=blocked_until THEN excluded.reason ELSE reason END,failures=failures+1,updated_at=excluded.updated_at`, serverID, service, remote, until, reason, time.Now().Unix())
	return err
}

func (d *DB) HoldTransferPool(serverID, service, pool, reason string, until int64) error {
	_, err := d.sql.Exec(`INSERT INTO transfer_account_pools(server_id,service_key,pool_key,blocked_until,reason,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(server_id,service_key,pool_key) DO UPDATE SET blocked_until=MAX(blocked_until,excluded.blocked_until),reason=CASE WHEN excluded.blocked_until>=blocked_until THEN excluded.reason ELSE reason END,updated_at=excluded.updated_at`, serverID, service, pool, until, reason, time.Now().Unix())
	return err
}

func (d *DB) ResetTransferCooldown(serverID, service, pool, remote string, pools []string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if remote != "" {
		_, err = tx.Exec(`UPDATE transfer_accounts SET blocked_until=0,reason='',updated_at=? WHERE server_id=? AND service_key=? AND remote=?`, time.Now().Unix(), serverID, service, remote)
	} else {
		_, err = tx.Exec(`UPDATE transfer_account_pools SET blocked_until=0,reason='',updated_at=? WHERE server_id=? AND service_key=? AND pool_key=?`, time.Now().Unix(), serverID, service, pool)
	}
	if err != nil {
		return err
	}
	if len(pools) > 0 {
		query, args := wakeAccountWaitQuery(serverID, pools)
		if _, err := tx.Exec(query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) WakeTransferAccountPools(serverID string, pools []string) error {
	if len(pools) == 0 {
		return nil
	}
	query, args := wakeAccountWaitQuery(serverID, pools)
	_, err := d.sql.Exec(query, args...)
	return err
}

func wakeAccountWaitQuery(serverID string, pools []string) (string, []any) {
	marks := make([]string, len(pools))
	args := []any{serverID}
	for i, pool := range pools {
		marks[i] = "?"
		args = append(args, pool)
	}
	return `UPDATE upload_jobs SET next_at=0 WHERE server_id=? AND status='retry' AND account_wait IN (` + strings.Join(marks, ",") + `)`, args
}
