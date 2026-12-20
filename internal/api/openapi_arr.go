package api

func addArrSchemas(spec, paths, serverID map[string]any) {
	number := schemaType("integer")
	boolean := schemaType("boolean")
	text := schemaType("string")

	schemas := spec["components"].(map[string]any)["schemas"].(map[string]apiSchema)
	schemas["ArrCounts"] = schemaObject(map[string]apiSchema{
		"total": number, "present": number, "missing": number,
		"cutoff_met": number, "cutoff_unmet": number, "in_queue": number,
		"strikes": number, "queue_total": number, "actions": number,
	})
	schemas["ArrItem"] = schemaObject(map[string]apiSchema{
		"external_id": number, "series_id": number, "parent_index": number, "item_index": number, "year": number,
		"monitored": boolean, "has_file": boolean, "released": boolean, "release_at": number,
		"upgrade_allowed": boolean, "custom_format_score": number, "cutoff_format_score": number,
		"min_format_score": number, "quality_cutoff_met": boolean, "score_cutoff_met": boolean, "cutoff_met": boolean,
		"custom_formats": schemaArray(text), "size_bytes": number, "in_queue": boolean,
		"last_searched_at": number, "search_count": number, "updated_at": number,
	}, "server_id", "instance_name", "instance_kind", "kind", "library", "title", "grandparent_title", "parent_title", "file_path", "mapped_path", "plex_item_key", "quality_profile", "quality_name", "last_search_reason")
	schemas["ArrQueueStrike"] = schemaObject(map[string]apiSchema{
		"queue_id": number, "size_bytes": number, "size_left_bytes": number, "last_size_left_bytes": number,
		"speed_bps": number, "eta_seconds": number, "stalled_strikes": number, "slow_strikes": number,
		"import_strikes": number, "ignored": boolean, "first_seen_at": number, "last_checked_at": number, "last_progress_at": number,
	}, "server_id", "instance_name", "instance_kind", "download_id", "title", "protocol", "download_client", "tracked_status", "tracked_state", "status_message", "last_strike_reason", "last_strike_kind")
	schemas["ArrAction"] = schemaObject(map[string]apiSchema{
		"id": number, "created_at": number,
	}, "server_id", "instance_name", "instance_kind", "action_type", "title", "library", "status", "detail", "actor")

	paths["/api/servers/{serverID}/arr/counts"] = map[string]any{
		"get": map[string]any{
			"summary":    "Summary counts for imported Sonarr/Radarr catalog, cutoff status, queue strikes, and history",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Arr summary counts", schemaRef("ArrCounts"))},
		},
	}
	paths["/api/servers/{serverID}/arr/items"] = map[string]any{
		"get": map[string]any{
			"summary":    "List imported Sonarr/Radarr items (missing, cutoff unmet, or all)",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Paged Arr items", schemaObject(map[string]apiSchema{"items": schemaArray(schemaRef("ArrItem")), "total": number, "page": number, "page_size": number, "total_pages": number}))},
		},
	}
	paths["/api/servers/{serverID}/arr/cleaner/queue"] = map[string]any{
		"get": map[string]any{
			"summary":    "Inspect tracked Sonarr/Radarr downloads and queue strike counts",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Queue strikes", schemaObject(map[string]apiSchema{"items": schemaArray(schemaRef("ArrQueueStrike"))}))},
		},
	}
	paths["/api/servers/{serverID}/arr/actions"] = map[string]any{
		"get": map[string]any{
			"summary":    "Paged history of Arr search bursts and queue cleaner strikes/removals",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Arr actions", schemaObject(map[string]apiSchema{"items": schemaArray(schemaRef("ArrAction")), "total": number, "page": number, "page_size": number, "total_pages": number}))},
		},
	}
	paths["/api/servers/{serverID}/arr/sync"] = map[string]any{
		"post": map[string]any{
			"summary":    "Synchronize catalog, custom format scores, and cutoffs from configured Sonarr/Radarr instances",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Sync result", schemaObject(map[string]apiSchema{"synced": number, "counts": schemaRef("ArrCounts")}))},
		},
	}
	paths["/api/servers/{serverID}/arr/hunt"] = map[string]any{
		"post": map[string]any{
			"summary":    "Trigger an Arr smart search burst for missing or cutoff-unmet items",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Hunt burst result", schemaObject(map[string]apiSchema{"searched": number}, "mode"))},
		},
	}
	paths["/api/servers/{serverID}/arr/items/search"] = map[string]any{
		"post": map[string]any{
			"summary":    "Trigger manual Sonarr/Radarr searches for selected items",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Search result", schemaObject(map[string]apiSchema{"searched": number}))},
		},
	}
	paths["/api/servers/{serverID}/arr/cleaner/run"] = map[string]any{
		"post": map[string]any{
			"summary":    "Run an Arr queue inspection and strike pass now",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Cleaner run result", schemaObject(map[string]apiSchema{"checked": number, "struck": number, "removed": number}))},
		},
	}
	paths["/api/servers/{serverID}/arr/cleaner/reset"] = map[string]any{
		"post": map[string]any{
			"summary":    "Reset queue strike counters for one or all tracked queue downloads",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Strikes reset", schemaObject(map[string]apiSchema{"reset": boolean}))},
		},
	}
	paths["/api/servers/{serverID}/arr/cleaner/remove"] = map[string]any{
		"post": map[string]any{
			"summary":    "Remove a stuck download via Sonarr/Radarr with optional client removal, blocklist, and redownload",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Removed via Sonarr/Radarr", schemaObject(map[string]apiSchema{"removed": boolean}))},
		},
	}
	paths["/api/servers/{serverID}/arr/pause"] = map[string]any{
		"post": map[string]any{
			"summary":    "Pause or resume automated Arr hunting and queue cleaning",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Pause state", schemaObject(map[string]apiSchema{"paused": boolean}))},
		},
	}
	paths["/api/servers/{serverID}/arr/settings"] = map[string]any{
		"get": map[string]any{
			"summary":    "Read Sonarr/Radarr integration, hunter, and queue cleaner settings (admin)",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Arr settings", schemaType("object"))},
		},
		"put": map[string]any{
			"summary":    "Update Sonarr/Radarr integration, hunter, and queue cleaner settings (admin)",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Saved Arr settings", schemaType("object"))},
		},
	}
	paths["/api/servers/{serverID}/arr/test"] = map[string]any{
		"post": map[string]any{
			"summary":    "Test connectivity against a Sonarr or Radarr instance (admin)",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Test result", schemaObject(map[string]apiSchema{"ok": boolean}, "app_name", "instance_name", "version"))},
		},
	}
}
