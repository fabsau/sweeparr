"""Temporary ratcheted modularity ceilings for pre-existing Sweeparr files.

Already decomposed:
  - internal/api/server_handlers.go (1,790 -> 9 files)
  - internal/api/auth_handlers.go   (1,273 -> 6 files)
  - internal/db/items_store.go      (1,338 -> 4 files)
  - internal/engine/worker.go       (1,293 -> 5 files)
  - web/src/views/ArrView.tsx       (1,319 -> 5 files)

Do NOT raise these limits or add new entries — burn both maps down to zero.
"""

from __future__ import annotations

LEGACY_FILE_CEILINGS: dict[str, int] = {
    "internal/engine/preview_provider.go": 1120,
    "internal/preview/mpg/client.go": 1050,
    "internal/engine/arr_orchestrator.go": 1030,
    "internal/engine/analysis_coordinator.go": 1020,
    "internal/engine/arr_cleaner.go": 1010,
    "internal/media/plex/client.go": 990,
    "internal/auth/auth.go": 930,
    "internal/engine/arr_autoscan.go": 910,
    "internal/engine/uploads.go": 910,
    "internal/db/arr_store.go": 860,
    "internal/db/auth_store.go": 670,
    "internal/config/config.go": 630,
    "internal/engine/chapters.go": 620,
    "internal/auth/oidc.go": 620,
    "internal/db/stats_store.go": 615,
    "internal/engine/capability_progress.go": 560,
    "internal/api/arr_handlers.go": 560,
    "internal/db/analysis_coordination.go": 560,
    "internal/db/db.go": 540,
    "internal/media/plex/parser.go": 520,
    "internal/engine/season_coordinator.go": 520,
    "internal/engine/status.go": 520,
    "internal/demo/demo.go": 510,
    "internal/engine/upload_maintenance.go": 500,
    "internal/auth/policy.go": 480,
    "internal/engine/transfer_settings.go": 480,
    "internal/db/reconciliation.go": 460,
    "internal/db/uploads.go": 460,
    "internal/api/activity.go": 450,
    "internal/arr/client.go": 450,
    "internal/engine/arr_settings.go": 450,
    "internal/upload/client.go": 450,
    "web/src/views/AccessView.tsx": 1530,
    "web/src/App.tsx": 1315,
    "web/src/components/Controls.tsx": 1090,
    "web/src/components/MediaExplorer.tsx": 1010,
    "web/src/views/ConnectionsSettingsView.tsx": 925,
    "web/src/components/EngineOperations.tsx": 910,
    "web/src/views/SettingsView.tsx": 885,
    "web/src/components/ActivityOperations.tsx": 790,
    "web/src/views/AccountView.tsx": 720,
    "web/src/types.ts": 715,
    "web/src/components/TransferEditors.tsx": 690,
    "web/src/views/ArrSettingsView.tsx": 685,
    "web/src/components/DataTable.tsx": 685,
    "web/src/views/QueueView.tsx": 660,
    "web/src/components/AuthGate.tsx": 560,
    "web/src/views/OverviewView.tsx": 520,
    "web/src/components/ServerSettingsSection.tsx": 505,
    "web/src/components/ServerModal.tsx": 500,
    "web/src/views/TransferSettingsView.tsx": 460,
    "web/src/views/ApiDocsView.tsx": 450,
    "web/src/components/arr/ArrCatalogTable.tsx": 430,
}

LEGACY_LONG_FUNCTIONS: frozenset[tuple[str, str]] = frozenset(
    {
        ("cmd/sweeparr/main.go", "runRotateMasterKey"),
        ("cmd/sweeparr/main.go", "runServer"),
        ("internal/api/auth_account.go", "registerAuthAccountRoutes"),
        ("internal/api/auth_admin_settings.go", "registerAuthAdminSettingsRoutes"),
        ("internal/api/auth_admin_users.go", "registerAuthAdminUsersRoutes"),
        ("internal/api/auth_apikeys.go", "registerAuthAPIKeyRoutes"),
        ("internal/api/auth_public.go", "registerAuthPublicRoutes"),
        ("internal/api/openapi.go", "OpenAPISpec"),
        ("internal/api/openapi_arr.go", "addArrSchemas"),
        ("internal/api/servers_control_items.go", "registerServerControlItemsRoutes"),
        ("internal/api/servers_control_uploads.go", "registerServerControlUploadsRoutes"),
        ("internal/api/servers_read_history.go", "registerServerReadHistoryRoutes"),
        ("internal/api/servers_read_items.go", "registerServerReadItemsRoutes"),
        ("internal/api/servers_read_transfers.go", "registerServerReadTransfersRoutes"),
        ("internal/api/servers_v1_control.go", "registerServerV1ControlRoutes"),
        ("internal/api/servers_webhooks_arr.go", "registerServerWebhookArrRoutes"),
        ("internal/api/servers_webhooks_plex.go", "registerServerWebhookPlexRoutes"),
        ("internal/config/arr.go", "Validate"),
        ("internal/config/upload_maintenance.go", "validateMaintenance"),
        ("internal/config/uploads.go", "Validate"),
        ("internal/db/items_query.go", "buildItemWhere"),
        ("internal/db/items_query.go", "QueryGroups"),
        ("internal/engine/engine.go", "AddServer"),
        ("internal/engine/rclone_bandwidth.go", "reconcileRcloneBandwidth"),
        ("internal/engine/upload_backfill.go", "reconcileCatalog"),
        ("internal/engine/worker_catalog.go", "syncCatalog"),
        ("internal/engine/worker_dispatch.go", "scanLoop"),
        ("internal/engine/worker_process.go", "processItem"),
        ("internal/engine/worker_telemetry.go", "pollTelemetry"),
    }
)
