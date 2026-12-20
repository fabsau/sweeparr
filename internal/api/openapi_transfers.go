package api

import (
	"maps"
	"slices"

	"github.com/fabsau/sweeparr/internal/config"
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

func rcloneOptionSchema() apiSchema {
	properties := map[string]apiSchema{}
	for name, kind := range config.RcloneOptionTypes() {
		switch kind {
		case "boolean":
			properties[name] = schemaType("boolean")
		case "text":
			properties[name] = apiSchema{"type": "string", "minLength": 1, "maxLength": 256}
		case "size":
			properties[name] = apiSchema{"oneOf": []apiSchema{{"type": "string", "minLength": 1, "maxLength": 256}, {"type": "integer", "minimum": 0, "maximum": 1e12}}}
		default:
			minimum := 0
			if name == "Transfers" || name == "Checkers" || name == "LowLevelRetries" {
				minimum = 1
			}
			properties[name] = apiSchema{"type": "integer", "minimum": minimum, "maximum": 1e12}
		}
	}
	return apiSchema{"type": "object", "nullable": true, "additionalProperties": false, "properties": properties, "description": "Canonical per-operation rclone RC performance options. Process-wide limits, backend settings and safety overrides belong in the dedicated rclone deployment."}
}

func addTransferSchemas(spec, paths, serverID map[string]any) {
	number := schemaType("integer")
	boolean := schemaType("boolean")
	text := schemaType("string")
	hours := schemaObject(map[string]apiSchema{"from_hour": number, "until_hour": number})
	hours["nullable"] = true
	remote := schemaObject(map[string]apiSchema{}, "remote", "prefix")
	remote["properties"].(map[string]apiSchema)["service_accounts"] = schemaArray(text)
	options := schemaRef("TransferRcloneOptions")
	rule := schemaObject(map[string]apiSchema{"count": number, "window_seconds": number, "cooldown_minutes": number}, "pattern")
	rates := schemaObject(map[string]apiSchema{
		"streams": number, "upload_kibps": number, "download_kibps": number, "torrent_upload_kibps": number,
	})
	tuning := map[string]apiSchema{
		"enabled": boolean, "rclone_url": text, "rclone_user": text, "staging_dir": text,
		"account_error_cooldown_minutes": number, "request_cooldown_seconds": number,
		"mappings": schemaArray(schemaRef("TransferMapping")), "maintenance": schemaArray(schemaRef("TransferTask")),
		"ignore_local_streams": boolean, "stall_timeout_seconds": number, "quota_cooldown_minutes": number,
		"stability_seconds": number, "webhook_only": boolean, "minimum_age_seconds": number, "max_attempts": number, "active_hours": hours, "stream_limits": schemaArray(schemaRef("TransferRate")),
	}
	settings := make(map[string]apiSchema, len(tuning)+6)
	maps.Copy(settings, tuning)
	settings["enabled"] = boolean
	settings["has_rclone_password"] = boolean
	settings["mappings"] = schemaArray(schemaRef("TransferMapping"))
	settings["maintenance"] = schemaArray(schemaRef("TransferTask"))
	settings["download_clients"] = schemaArray(schemaRef("DownloadClient"))
	config := schemaObject(settings, "rclone_url", "rclone_user", "staging_dir")
	config["nullable"] = true
	dlClient := schemaObject(map[string]apiSchema{"has_password": boolean, "ssl_verify": boolean}, "name", "kind", "url", "username")
	dlClient["properties"].(map[string]apiSchema)["password"] = apiSchema{"type": "string", "writeOnly": true, "maxLength": 512}
	schemas := map[string]apiSchema{
		"TransferAccount":       schemaObject(map[string]apiSchema{"blocked_until": number, "failures": number, "updated_at": number}, "remote", "reason"),
		"TransferAccountPool":   schemaObject(map[string]apiSchema{"blocked_until": number, "accounts": schemaArray(schemaRef("TransferAccount"))}, "id", "label", "active", "reason"),
		"TransferAccountPools":  schemaObject(map[string]apiSchema{"pools": schemaArray(schemaRef("TransferAccountPool"))}),
		"TransferRcloneOptions": rcloneOptionSchema(),
		"TransferRate":          rates,
		"TransferPolicy":        schemaObject(tuning),
		"TransferSettings":      config,
		"TransferErrorRule":     rule,
		"TransferMapping":       schemaObject(map[string]apiSchema{"analysis_mode": {"type": "string", "enum": []string{"required", "none"}}, "rclone_options": options, "error_rules": schemaArray(schemaRef("TransferErrorRule")), "start_size_gib": schemaType("number"), "check_interval_minutes": number, "remove_empty_dir_depth": number, "unthrottled": boolean, "service_accounts": schemaArray(text), "exclude": schemaArray(text)}, "source", "destination", "remote", "verified_remote_mount", "after_upload_task"),
		"TransferTask": schemaObject(map[string]apiSchema{
			"rclone_options": options, "exclude": schemaArray(text), "source": remote, "targets": schemaArray(remote), "every_minutes": number, "max_deletes": number, "mirror": boolean, "dry_run": boolean, "allow_tree_deletes": boolean, "allow_unanalyzed_media": boolean,
		}, "name", "kind", "marker_dir"),
		"DownloadClient":           dlClient,
		"TransferSettingsResponse": schemaObject(map[string]apiSchema{"settings": schemaRef("TransferSettings")}),
	}
	schemas["TransferPolicy"]["properties"].(map[string]apiSchema)["rclone_password"] = apiSchema{"type": "string", "writeOnly": true, "maxLength": 512}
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
	paths["/api/servers/{serverID}/uploads/test"] = map[string]any{"post": map[string]any{"summary": "Test rclone RC connection (admin)", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": jsonResponse("Connection verified", schemaObject(map[string]apiSchema{"ok": boolean}, "version"))}}}
	paths["/api/servers/{serverID}/download-clients"] = map[string]any{
		"get": map[string]any{"summary": "Read configured download clients", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": jsonResponse("Download clients", schemaObject(map[string]apiSchema{"clients": schemaArray(schemaRef("DownloadClient"))}))}},
		"put": map[string]any{"summary": "Update configured download clients (admin)", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": jsonResponse("Saved download clients", schemaObject(map[string]apiSchema{"clients": schemaArray(schemaRef("DownloadClient"))}))}},
	}
	paths["/api/servers/{serverID}/download-clients/test"] = map[string]any{"post": map[string]any{"summary": "Test download client connectivity (admin)", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": jsonResponse("Download client verified", schemaObject(map[string]apiSchema{"ok": boolean, "download_limit_bps": number}))}}}
	paths["/api/servers/{serverID}/uploads/accounts"] = map[string]any{"get": map[string]any{"summary": "Read configured rclone account availability, cooldowns and last selections (admin)", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": jsonResponse("Configured account pools", schemaRef("TransferAccountPools"))}}}
	paths["/api/servers/{serverID}/uploads/accounts/reset"] = map[string]any{"post": map[string]any{"summary": "Reset a configured account or pool cooldown and wake only account waits (admin)", "parameters": []map[string]any{serverID}, "requestBody": map[string]any{"required": true, "content": jsonContent(schemaObject(map[string]apiSchema{}, "pool", "remote"))}, "responses": map[string]any{"200": jsonResponse("Cooldown reset", schemaObject(map[string]apiSchema{"reset": boolean}))}}}
}
