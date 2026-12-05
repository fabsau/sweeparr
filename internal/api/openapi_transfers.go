package api

import (
	"maps"
	"slices"
)

type apiSchema map[string]any

func schemaType(typ string) apiSchema { return apiSchema{"type": typ} }

func schemaRef(name string) apiSchema {
	return apiSchema{"$ref": "#/components/schemas/" + name}
}

func schemaArray(items apiSchema) apiSchema {
	return apiSchema{"type": "array", "items": items, "nullable": true}
}

func schemaObject(fields map[string]apiSchema, names ...string) apiSchema {
	for _, name := range names {
		fields[name] = schemaType("string")
	}
	required := make([]string, 0, len(fields))
	for name := range fields {
		required = append(required, name)
	}
	slices.Sort(required)
	return apiSchema{"type": "object", "properties": fields, "required": required}
}

func jsonContent(schema apiSchema) map[string]any {
	return map[string]any{"application/json": map[string]any{"schema": schema}}
}

func jsonResponse(description string, schema apiSchema) map[string]any {
	return map[string]any{"description": description, "content": jsonContent(schema)}
}

func addTransferSchemas(spec, paths, serverID map[string]any) {
	number := schemaType("integer")
	boolean := schemaType("boolean")
	text := schemaType("string")
	hours := schemaObject(map[string]apiSchema{"from_hour": number, "until_hour": number})
	hours["nullable"] = true
	remote := schemaObject(map[string]apiSchema{}, "remote", "prefix")
	options := apiSchema{"type": "object", "nullable": true, "additionalProperties": apiSchema{"oneOf": []apiSchema{schemaType("string"), schemaType("number"), schemaType("boolean")}}}
	rule := schemaObject(map[string]apiSchema{"count": number, "window_seconds": number, "cooldown_minutes": number}, "pattern")
	rates := schemaObject(map[string]apiSchema{
		"streams": number, "upload_kibps": number, "download_kibps": number, "torrent_upload_kibps": number,
	})
	tuning := map[string]apiSchema{
		"mappings": schemaArray(schemaRef("TransferMapping")), "maintenance": schemaArray(schemaRef("TransferTask")),
		"ignore_local_streams": boolean, "stall_timeout_seconds": number, "quota_cooldown_minutes": number,
		"minimum_age_seconds": number, "max_attempts": number, "active_hours": hours, "stream_limits": schemaArray(schemaRef("TransferRate")),
	}
	settings := make(map[string]apiSchema, len(tuning)+6)
	maps.Copy(settings, tuning)
	settings["enabled"] = boolean
	settings["mappings"] = schemaArray(schemaRef("TransferMapping"))
	settings["maintenance"] = schemaArray(schemaRef("TransferTask"))
	settings["download_clients"] = schemaArray(schemaRef("DownloadClient"))
	config := schemaObject(settings, "rclone_url", "rclone_user", "rclone_password_file", "staging_dir")
	config["nullable"] = true
	schemas := map[string]apiSchema{
		"TransferRate":      rates,
		"TransferPolicy":    schemaObject(tuning),
		"TransferSettings":  config,
		"TransferErrorRule": rule,
		"TransferMapping":   schemaObject(map[string]apiSchema{"analysis_mode": {"type": "string", "enum": []string{"required", "none"}}, "rclone_options": options, "error_rules": schemaArray(schemaRef("TransferErrorRule")), "start_size_gib": schemaType("number"), "check_interval_minutes": number, "remove_empty_dir_depth": number, "unthrottled": boolean, "service_accounts": schemaArray(text), "exclude": schemaArray(text)}, "source", "destination", "remote", "verified_remote_mount", "after_upload_task"),
		"TransferTask": schemaObject(map[string]apiSchema{
			"rclone_options": options, "exclude": schemaArray(text), "source": remote, "targets": schemaArray(remote), "every_minutes": number, "max_deletes": number, "mirror": boolean, "dry_run": boolean, "allow_tree_deletes": boolean,
		}, "name", "kind", "marker_dir"),
		"DownloadClient":           schemaObject(map[string]apiSchema{}, "name", "kind", "url", "secret_file", "username"),
		"TransferSettingsResponse": schemaObject(map[string]apiSchema{"editable": boolean, "settings": schemaRef("TransferSettings")}),
	}
	spec["components"].(map[string]any)["schemas"] = schemas
	paths["/api/servers/{serverID}/uploads/settings"] = map[string]any{
		"get": map[string]any{
			"operationId": "getTransferSettings", "summary": "Read transfer settings",
			"parameters": []map[string]any{serverID},
			"responses":  map[string]any{"200": jsonResponse("Transfer settings", schemaRef("TransferSettingsResponse"))},
		},
		"put": map[string]any{
			"operationId": "setTransferSettings", "summary": "Update transfer policy",
			"parameters":  []map[string]any{serverID},
			"requestBody": map[string]any{"required": true, "content": jsonContent(schemaRef("TransferPolicy"))},
			"responses":   map[string]any{"200": jsonResponse("Saved transfer settings", schemaRef("TransferSettingsResponse"))},
		},
	}
}
