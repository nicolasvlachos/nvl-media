package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

type obj = map[string]any

func ref(name string) obj { return obj{"$ref": "#/components/schemas/" + name} }
func textType() obj       { return obj{"type": "string"} }
func boolType() obj       { return obj{"type": "boolean"} }
func integer(min, max int64) obj {
	v := obj{"type": "integer", "minimum": min}
	if max > 0 {
		v["maximum"] = max
	}
	return v
}
func enum(values ...string) obj { return obj{"type": "string", "enum": values} }
func nullable(item obj) obj     { return obj{"anyOf": []obj{item, {"type": "null"}}} }
func array(item obj) obj        { return obj{"type": "array", "items": item} }
func dictionary(item obj) obj   { return obj{"type": "object", "additionalProperties": item} }
func shape(properties obj, required ...string) obj {
	v := obj{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		v["required"] = required
	}
	return v
}
func param(name, where string, required bool, schema obj, description string) obj {
	out := obj{"name": name, "in": where, "required": required, "schema": schema}
	if description != "" {
		out["description"] = description
	}
	return out
}
func jsonContent(schema obj) obj { return obj{"application/json": obj{"schema": schema}} }
func jsonBody(schema obj) obj    { return obj{"required": true, "content": jsonContent(schema)} }
func rawBody() obj {
	return obj{"required": true, "description": "Raw bytes, not multipart/form-data; use application/octet-stream or the file MIME type. Server determines MIME from content.", "content": obj{"application/octet-stream": obj{"schema": obj{"type": "string", "format": "binary"}}, "*/*": obj{"schema": obj{"type": "string", "format": "binary"}}}}
}

// Upload and source replacement share raw and browser form transport.
func formOrRawBody(properties obj) obj {
	b := rawBody()
	properties["file"] = obj{"type": "string", "format": "binary", "description": "Exactly one file, with filename from the part Content-Disposition."}
	b["description"] = "Raw file bytes or multipart/form-data with exactly one file. Optional fields may also be supplied by query where documented, never both. Server determines MIME from actual bytes; form envelope is validated before publication."
	b["content"].(obj)["multipart/form-data"] = obj{"schema": shape(properties, "file")}
	return b
}
func formJSON(schema obj) obj {
	return obj{"type": "string", "contentMediaType": "application/json", "contentSchema": schema, "description": "A JSON object encoded as a text form field."}
}

type apiOperation struct {
	id, summary, status string
	response            obj
	body                obj
	parameters          []obj
}

// openAPI uses the runtime route registry as the set of operations. Missing
// specifications or extra paths fail generation. Wire schemas are explicit
// rather than inferred from persistence structs (which must never be exposed).
func openAPI() obj {
	str, boolean := textType(), boolType()
	uuid := obj{"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}
	token := obj{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$"}
	date := obj{"type": "string", "format": "date-time"}
	digest := obj{"type": "string", "pattern": "^[0-9a-f]{64}$"}
	visibility := enum("public", "private")
	tags := array(str)
	stringsMap := dictionary(str)
	translations := dictionary(ref("Translation"))
	placement := obj{"collection": token, "locale": str, "position": integer(0, 2147483647), "pin_revision": boolean, "metadata": stringsMap}
	attach := obj{"asset_id": uuid}
	for k, v := range placement {
		attach[k] = v
	}
	schemas := obj{
		"Error":          shape(obj{"error": str}, "error"),
		"Translation":    shape(obj{"title": str, "alt": str, "caption": str, "description": str}),
		"Presentation":   shape(obj{"tags": tags, "metadata": stringsMap, "translations": translations}),
		"MetadataPatch":  shape(obj{"filename": nullable(str), "tags": nullable(tags), "metadata": nullable(stringsMap), "translations": nullable(translations)}),
		"Asset":          shape(obj{"id": uuid, "filename": str, "mime": str, "size": integer(1, 0), "visibility": visibility, "revision": integer(1, 0), "created_at": date, "updated_at": date, "presentation": ref("Presentation")}, "id", "filename", "mime", "size", "visibility", "revision", "created_at", "updated_at", "presentation"),
		"Attachment":     shape(obj{"id": uuid, "asset_id": uuid, "owner_type": token, "owner_id": token, "slot": token, "collection": token, "locale": str, "position": integer(0, 2147483647), "pinned_revision": integer(1, 0), "metadata": stringsMap}, "id", "asset_id", "owner_type", "owner_id", "slot", "collection", "position"),
		"Placement":      shape(placement),
		"Attach":         shape(attach, "asset_id"),
		"Sync":           shape(obj{"attachments": array(ref("Attach"))}, "attachments"),
		"Order":          shape(obj{"attachment_ids": array(uuid)}, "attachment_ids"),
		"UploadResult":   shape(obj{"asset": ref("Asset"), "attachment": ref("Attachment")}, "asset"),
		"Variation":      shape(obj{"label": token, "source_revision": integer(1, 0), "mime": str, "size": integer(1, 0), "width": integer(1, 4096), "height": integer(1, 4096), "set": token, "placeholder": str}, "label", "source_revision", "mime", "size", "width", "height"),
		"PlacedMedia":    shape(obj{"attachment": ref("Attachment"), "asset": ref("Asset"), "variations": array(ref("Variation"))}, "attachment", "asset", "variations"),
		"Slot":           shape(obj{"name": token, "visibility": visibility, "reusable": boolean, "max_files": integer(0, 0), "max_bytes": integer(1, 1<<30), "mimes": tags, "conversion_labels": tags, "conversion_mimes": tags, "auto_convert": boolean, "multipart": boolean, "fallback_urls": stringsMap}, "name", "visibility", "reusable", "max_files", "max_bytes", "mimes", "conversion_labels", "conversion_mimes", "auto_convert", "multipart"),
		"Catalog":        shape(obj{"assets": array(ref("Asset")), "next": uuid}, "assets"),
		"SignRequest":    shape(obj{"asset_id": uuid, "attachment_id": uuid, "variation": token, "ttl_seconds": integer(1, 3600)}, "ttl_seconds"),
		"SignedLink":     shape(obj{"url": str}, "url"),
		"BeginUpload":    shape(obj{"filename": str, "size": integer(1, 1<<30), "part_size": integer(64<<10, 16<<20), "sha256": digest, "ttl_seconds": integer(60, 86400)}, "filename", "size", "part_size", "sha256", "ttl_seconds"),
		"Session":        shape(obj{"id": uuid, "size": integer(1, 0), "part_size": integer(1, 0), "received": array(integer(1, 10000)), "expires_at": date, "state": enum("receiving", "completing", "finished", "aborted"), "asset_id": uuid}, "id", "size", "part_size", "received", "expires_at", "state"),
		"CompleteUpload": shape(obj{"placement": obj{"anyOf": []obj{ref("Placement"), {"type": "null"}}}}),
		"QueuedJob":      shape(obj{"job_id": uuid, "state": enum("pending", "running", "succeeded", "failed")}, "job_id", "state"),
	}
	const slot = "/owners/{owner_type}/{owner_id}/slots/{slot}"
	query := func(name string, schema obj, required bool, desc string) obj {
		return param(name, "query", required, schema, desc)
	}
	header := func(name string, schema obj, required bool, desc string) obj {
		return param(name, "header", required, schema, desc)
	}
	file := query("filename", str, false, "Raw uploads only: required unless Content-Disposition supplies attachment; filename (not both). Form uploads use the file part name.")
	disposition := header("Content-Disposition", str, false, "Raw uploads only: alternative to filename query parameter.")
	checksum := header("X-Content-SHA256", digest, false, "Optional SHA-256 of file bytes, not form envelope. Do not combine with form sha256 field.")
	truth := enum("true", "false", "1", "0")
	// OpenAPI cannot express a parameter that only a form body may replace.
	revision := query("expected_revision", integer(1, 0), false, "Required as query or form field, never both: compare-and-swap current revision.")
	revision["x-nvl-required-unless-form"] = true
	manifest := map[string]apiOperation{
		"GET " + slot:                                  {"describeSlot", "Read safe slot constraints", "200", ref("Slot"), nil, nil},
		"GET " + slot + "/attachments":                 {"listAttachments", "List placements", "200", array(ref("Attachment")), nil, nil},
		"GET " + slot + "/media":                       {"listPlacedMedia", "List placements, effective source revisions and variations", "200", array(ref("PlacedMedia")), nil, nil},
		"POST " + slot + "/attachments":                {"attach", "Attach an asset or replace a single-slot placement", "200", ref("Attachment"), jsonBody(ref("Attach")), []obj{query("replace", truth, false, "Replace single-slot placement atomically.")}},
		"PUT " + slot + "/attachments":                 {"sync", "Replace the desired placement set; empty array clears", "200", array(ref("Attachment")), jsonBody(ref("Sync")), nil},
		"DELETE " + slot + "/attachments/{attachment}": {"detach", "Detach without deleting bytes", "204", nil, nil, nil},
		"PUT " + slot + "/order":                       {"reorder", "Reorder all attachments", "204", nil, jsonBody(ref("Order")), nil},
		"POST " + slot + "/uploads":                    {"upload", "Upload raw bytes or browser form; default atomically attaches", "201", ref("UploadResult"), formOrRawBody(obj{"mode": enum("attach", "asset", "replace"), "deduplicate": truth, "pin_revision": truth, "collection": token, "locale": token, "position": integer(0, 2147483647), "sha256": digest, "metadata": formJSON(stringsMap), "presentation": formJSON(ref("Presentation"))}), []obj{file, disposition, checksum, query("mode", enum("attach", "asset", "replace"), false, "Default attach; asset leaves unplaced, replace requires a single-file slot."), query("deduplicate", truth, false, "Only explicitly reusable public assets."), query("pin_revision", truth, false, "Not accepted in asset mode."), query("collection", token, false, "Not accepted in asset mode."), query("locale", token, false, "Not accepted in asset mode."), query("position", integer(0, 2147483647), false, "Not accepted in asset mode.")}},
		"POST " + slot + "/links":                      {"issueLink", "Issue a scoped, expiring signed download grant", "200", ref("SignedLink"), jsonBody(ref("SignRequest")), nil},
		"POST " + slot + "/multipart":                  {"beginMultipart", "Begin application-proxied private resumable upload", "201", ref("Session"), jsonBody(ref("BeginUpload")), nil},
		"GET /assets":                                  {"catalog", "List reusable public assets (global catalog grant)", "200", ref("Catalog"), nil, []obj{query("after", uuid, false, "Opaque previous page cursor."), query("limit", integer(1, 100), false, "Default 25.")}},
		"GET /assets/{asset}":                          {"readAsset", "Read safe asset metadata", "200", ref("Asset"), nil, nil},
		"PATCH /assets/{asset}":                        {"updateMetadata", "Patch presentation fields; omitted/null fields are unchanged", "200", ref("Asset"), jsonBody(ref("MetadataPatch")), nil},
		"DELETE /assets/{asset}":                       {"deleteUnused", "Tombstone unused asset and queue purge", "204", nil, nil, nil},
		"GET /assets/{asset}/usages":                   {"usages", "List reverse uses (privileged grant)", "200", array(ref("Attachment")), nil, nil},
		"PUT /assets/{asset}/source":                   {"replaceSource", "Publish an immutable new source revision", "200", ref("Asset"), formOrRawBody(obj{"expected_revision": integer(1, 0), "sha256": digest}), []obj{file, disposition, checksum, revision}},
		"POST /assets/{asset}/conversions/{label}":     {"queueConversion", "Queue a registered named conversion", "202", ref("QueuedJob"), nil, nil},
		"GET /multipart/{session}":                     {"multipartStatus", "Read resumable session state", "200", ref("Session"), nil, nil},
		"PUT /multipart/{session}/parts/{number}":      {"putPart", "Upload one numbered chunk; exact-byte replay only", "200", ref("Session"), rawBody(), []obj{header("X-Content-SHA256", digest, true, "Supply exactly one SHA-256 header for the chunk.")}},
		"POST /multipart/{session}/complete":           {"completeMultipart", "Verify, scan and publish; identical successful replay returns existing result", "200", ref("UploadResult"), jsonBody(ref("CompleteUpload")), nil},
		"DELETE /multipart/{session}":                  {"abortMultipart", "Abort receiving session and retire staged chunks", "204", nil, nil, nil},
	}
	paths := obj{}
	pathParam := regexp.MustCompile(`\{([^}]+)\}`)
	for _, rt := range httpmedia.APIEndpoints() {
		key := rt.Method + " " + rt.Path
		spec, ok := manifest[key]
		if !ok {
			must(fmt.Errorf("OpenAPI specification missing for %s", key))
		}
		delete(manifest, key)
		params := []obj{}
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -1) {
			name := m[1]
			schema := token
			switch name {
			case "asset", "attachment", "session":
				schema = uuid
			case "number":
				schema = integer(1, 10000)
			}
			params = append(params, param(name, "path", true, schema, ""))
		}
		params = append(params, spec.parameters...)
		success := obj{"description": "Success"}
		if spec.response != nil {
			success["content"] = jsonContent(spec.response)
		}
		responses := obj{spec.status: success}
		for status, desc := range map[string]string{"400": "Invalid request", "401": "Unauthenticated", "403": "Forbidden or mutation denied", "404": "Not found", "409": "Conflict, stale revision, or asset in use", "413": "Limit exceeded", "503": "Infrastructure unavailable"} {
			responses[status] = obj{"description": desc, "content": jsonContent(ref("Error"))}
		}
		if rt.Mutates {
			responses["405"] = obj{"description": "Writes disabled", "content": jsonContent(ref("Error"))}
		}
		op := obj{"operationId": spec.id, "summary": spec.summary, "responses": responses, "x-nvl-mutation-guard-required": rt.Mutates}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if spec.body != nil {
			op["requestBody"] = spec.body
		}
		if paths[rt.Path] == nil {
			paths[rt.Path] = obj{}
		}
		paths[rt.Path].(obj)[strings.ToLower(rt.Method)] = op
	}
	if len(manifest) != 0 {
		must(fmt.Errorf("OpenAPI contains %d unregistered operations", len(manifest)))
	}
	return obj{"openapi": "3.1.0", "info": obj{"title": "NVL Go Media management API", "version": "1.0.0", "description": "Mount-relative optional management API. Every operation requires a host-verified actor. Host authentication (bearer, cookie, or another mechanism), mutation admission and limits are configured by the host; no universal credential scheme is declared. Unknown/duplicate query parameters are rejected. JSON members must be unique, use the documented case for schema properties and contain valid Unicode. Completed uploads replay the original revision after replacement. Download handlers are separately mounted and documented in docs/http-api.md. Operator jobs, purge and other administrative actions remain Go-only."}, "paths": paths, "components": obj{"schemas": schemas}}
}

// laravelOpenAPI describes the Laravel web middleware as well as the media
// handlers. Keep the framework-independent contract strict.
func laravelOpenAPI() obj {
	doc := openAPI()
	info := doc["info"].(obj)
	info["title"] = "NVL Go Media management API for Laravel Go"
	info["description"] = info["description"].(string) + " On web mutations Laravel can also reject a CSRF check before dispatching the media handler."
	schemas := doc["components"].(obj)["schemas"].(obj)
	schemas["LaravelCSRFError"] = shape(obj{"message": textType()}, "message")
	for _, rt := range httpmedia.APIEndpoints() {
		if !rt.Mutates {
			continue
		}
		op := doc["paths"].(obj)[rt.Path].(obj)[strings.ToLower(rt.Method)].(obj)
		op["responses"].(obj)["403"] = obj{
			"description": "Media policy or mutation guard denied the request, or Laravel rejected the CSRF check",
			"content":     jsonContent(obj{"oneOf": []obj{ref("Error"), ref("LaravelCSRFError")}}),
		}
	}
	return doc
}
