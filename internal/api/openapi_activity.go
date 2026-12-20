package api

func addActivitySchemas(spec, paths, serverID map[string]any) {
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]apiSchema)
	integer := schemaType("integer")
	text := schemaType("string")
	schemas["MediaTransferState"] = schemaObject(map[string]apiSchema{"total": integer, "completed": integer, "waiting": integer, "queued": integer, "running": integer, "retrying": integer, "failed": integer, "bytes": integer, "completed_bytes": integer, "retry_at": integer}, "status")
	schemas["CapabilityReport"] = schemaObject(map[string]apiSchema{"checked": integer, "verified": integer, "requested": integer, "attempts": integer, "next": integer}, "name", "state", "error")
	schemas["TransferJob"] = apiSchema{"type": "object", "properties": map[string]any{"evidence": schemaArray(schemaRef("CapabilityReport")), "id": integer, "item_key": text, "account": text, "kind": text, "title": text, "library": text, "path": text, "status": text, "bytes": integer, "attempts": integer, "next_at": integer, "finished_at": integer, "created_at": integer, "error": text, "can_retry": schemaType("boolean"), "task": schemaRef("TransferTask")}, "required": []string{"id", "kind", "title", "library", "path", "status", "bytes", "attempts", "created_at", "can_retry"}}
	schemas["TransferJobPage"] = schemaObject(map[string]apiSchema{"items": schemaArray(schemaRef("TransferJob")), "total": integer})
	for _, entry := range []struct{ path, name, list string }{{"items", "CatalogItem", "items"}, {"groups", "CatalogGroup", "groups"}} {
		schemas[entry.name] = apiSchema{"type": "object", "properties": map[string]any{"transfer": schemaRef("MediaTransferState")}, "additionalProperties": true}
		page := schemaObject(map[string]apiSchema{entry.list: schemaArray(schemaRef(entry.name)), "total": integer, "page": integer, "page_size": integer, "total_pages": integer})
		path := "/api/servers/{serverID}/" + entry.path
		definition, ok := paths[path].(map[string]any)
		if !ok {
			definition = map[string]any{"get": map[string]any{"summary": "Read catalog with transfer state", "parameters": []map[string]any{serverID}}}
			paths[path] = definition
		}
		definition["get"].(map[string]any)["responses"] = map[string]any{"200": jsonResponse("Catalog with current file transfer state", page)}
	}
	jobs := paths["/api/servers/{serverID}/uploads"].(map[string]any)["get"].(map[string]any)
	jobs["responses"] = map[string]any{"200": jsonResponse("Durable transfer jobs", schemaRef("TransferJobPage"))}
	jobParams := []map[string]any{serverID}
	for _, name := range []string{"item_key", "include_hidden", "search", "status", "kind", "page", "page_size", "sort"} {
		jobParams = append(jobParams, map[string]any{"name": name, "in": "query", "schema": text})
	}
	jobs["parameters"] = jobParams
	schemas["ActivityRow"] = schemaObject(map[string]apiSchema{"record_id": integer, "bytes": integer, "time": integer, "next_at": integer, "priority": integer, "duration_ms": integer, "parent_index": integer, "item_index": integer, "can_retry": schemaType("boolean"), "added_caps": apiSchema{"type": "array", "items": text}, "missing_caps": apiSchema{"type": "array", "items": text}}, "id", "operation", "item_key", "title", "library", "kind", "grandparent_title", "parent_title", "status", "detail", "actor")
	schemas["ActivityPage"] = schemaObject(map[string]apiSchema{"items": apiSchema{"type": "array", "items": schemaRef("ActivityRow")}, "total": integer, "total_pages": integer})
	parameters := []map[string]any{serverID}
	for _, name := range []string{"view", "item_key", "search", "status", "operation", "library", "capability", "sort", "since", "column_title", "column_actor", "selection", "page", "page_size"} {
		parameters = append(parameters, map[string]any{"name": name, "in": "query", "schema": text})
	}
	paths["/api/servers/{serverID}/activity/operations"] = map[string]any{"get": map[string]any{"summary": "Read the combined analysis and transfer queue or history", "parameters": parameters, "responses": map[string]any{"200": jsonResponse("Matching operations", schemaRef("ActivityPage"))}}}
	paths["/api/servers/{serverID}/activity/operations/export"] = map[string]any{"get": map[string]any{"summary": "Stream all matching operations as CSV or JSON", "parameters": append(parameters, map[string]any{"name": "format", "in": "query", "schema": text}), "responses": map[string]any{"200": map[string]any{"description": "Complete filtered export; X-Export-Status trailer reports success or failure"}}}}
	paths["/api/servers/{serverID}/control/pause-all"] = map[string]any{"post": map[string]any{"summary": "Pause or resume analysis and transfers on one server", "parameters": []map[string]any{serverID}, "requestBody": map[string]any{"required": true, "content": jsonContent(schemaObject(map[string]apiSchema{"paused": schemaType("boolean")}))}, "responses": map[string]any{"200": map[string]any{"description": "Updated server status"}}}}
	paths["/api/servers/{serverID}/activity/history/clear"] = map[string]any{"post": map[string]any{"summary": "Clear analysis and finished transfer history; preserve pending operations and files", "parameters": []map[string]any{serverID}, "responses": map[string]any{"200": map[string]any{"description": "History cleared"}}}}

	for _, path := range []string{"/api/servers/{serverID}/items", "/api/servers/{serverID}/groups", "/api/servers/{serverID}/items/keys", "/api/servers/{serverID}/export"} {
		if definition, ok := paths[path].(map[string]any); ok {
			if get, ok := definition["get"].(map[string]any); ok {
				existing, _ := get["parameters"].([]map[string]any)
				get["parameters"] = append(existing, map[string]any{"name": "added_since", "in": "query", "schema": apiSchema{"type": "string", "enum": []string{"1h", "24h", "7d", "30d"}}})
			}
		}
	}
}
