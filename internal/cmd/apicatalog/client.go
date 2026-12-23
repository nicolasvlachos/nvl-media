package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

// The two default contracts stay strict. Only the opt-in profile negotiates
// rich errors and exposes the UI endpoints.
func clientOpenAPI() obj {
	doc := laravelOpenAPI()
	doc["info"].(obj)["title"] = "NVL Go Media client API for Laravel Go"
	paths := doc["paths"].(obj)
	schemas := doc["components"].(obj)["schemas"].(obj)
	variation := schemas["Variation"].(obj)
	props := obj{"url": textType()}
	for name, s := range variation["properties"].(obj) {
		props[name] = s
	}
	schemas["VariantResource"] = shape(props, "url", "label", "source_revision", "mime", "size", "width", "height")
	schemas["Resource"] = shape(obj{"url": textType(), "asset": ref("Asset"), "attachment": ref("Attachment"), "variations": dictionary(ref("VariantResource")), "srcsets": dictionary(textType())}, "url", "asset", "attachment", "variations", "srcsets")
	schemas["LibraryItem"] = shape(obj{"asset": ref("Asset"), "owner_type": textType(), "owner_id": textType(), "slot": textType(), "url": textType(), "variations": dictionary(ref("VariantResource")), "srcsets": dictionary(textType())}, "asset", "owner_type", "owner_id", "slot", "url", "variations", "srcsets")
	// Cursors are opaque strings. Clients return them unchanged.
	schemas["LibraryPage"] = shape(obj{"items": array(ref("LibraryItem")), "next": textType()}, "items")
	schemas["ConversionStatus"] = shape(obj{"label": textType(), "revision": integer(1, 0), "state": enum("pending", "processing", "ready", "failed", "obsolete")}, "label", "revision", "state")
	limits := obj{"slot": ref("Slot")}
	required := []string{"slot", "max_raw_bytes", "max_form_file_bytes", "max_form_overhead_bytes", "max_multipart_bytes", "max_part_bytes", "proxy_body_bytes", "scanner_bytes"}
	for _, key := range required[1:] {
		limits[key] = integer(0, 0)
	}
	schemas["UploadLimits"] = shape(limits, required...)
	schemas["ValidationError"] = shape(obj{"error": textType(), "field": textType(), "details": shape(obj{"reason": textType(), "max_bytes": integer(1, 0)}, "reason")}, "error", "field", "details")
	uuid := schemas["Asset"].(obj)["properties"].(obj)["id"].(obj)
	date := obj{"type": "string", "format": "date-time"}
	token := schemas["Attachment"].(obj)["properties"].(obj)["owner_type"].(obj)
	query := func(k string, s obj) obj { return param(k, "query", false, s, "") }
	const slot = "/owners/{owner_type}/{owner_id}/slots/{slot}"
	ops := map[string]apiOperation{
		"/library":          {"searchLibrary", "Search the host-authorized reusable library", "200", ref("LibraryPage"), nil, nil},
		slot + "/resources": {"listResources", "List ready variants and authenticated delivery URLs", "200", array(ref("Resource")), nil, nil},
		slot + "/limits":    {"uploadLimits", "Effective file budgets with reserved form overhead", "200", ref("UploadLimits"), nil, nil},
		slot + "/attachments/{attachment}/conversions/{job}": {"conversionStatus", "Read the effective conversion state at one placement", "200", ref("ConversionStatus"), nil, nil},
	}
	re := regexp.MustCompile(`\{([^}]+)\}`)
	for _, rt := range httpmedia.ClientEndpoints() {
		s, ok := ops[rt.Path]
		if !ok || rt.Method != "GET" {
			must(fmt.Errorf("undocumented client operation %s", rt.Path))
		}
		delete(ops, rt.Path)
		params := []obj{}
		for _, m := range re.FindAllStringSubmatch(rt.Path, -1) {
			v := token
			if m[1] == "attachment" || m[1] == "job" {
				v = uuid
			}
			params = append(params, param(m[1], "path", true, v, ""))
		}
		if rt.Path == "/library" {
			params = append(params, query("q", textType()), query("tag", textType()), query("mime", textType()), query("order", enum("id", "name", "newest", "oldest")), query("unused", boolType()), query("from", date), query("before", date), query("limit", integer(1, 100)), query("after", textType()))
		}
		responses := obj{"200": obj{"description": "Success", "content": jsonContent(s.response)}}
		for code, r := range paths[slot].(obj)["get"].(obj)["responses"].(obj) {
			if !strings.HasPrefix(code, "2") {
				responses[code] = r
			}
		}
		paths[rt.Path] = obj{"get": obj{"operationId": s.id, "summary": s.summary, "parameters": params, "responses": responses, "x-nvl-mutation-guard-required": false, "x-nvl-client": true}}
	}
	if len(ops) > 0 {
		must(fmt.Errorf("unregistered client operations"))
	}
	for _, methods := range paths {
		for _, value := range methods.(obj) {
			op := value.(obj)
			params, _ := op["parameters"].([]obj)
			op["parameters"] = append(params, param("X-Media-Errors", "header", false, enum("detailed"), "Request field and reason on validation errors."))
			for _, code := range []string{"400", "413"} {
				op["responses"].(obj)[code].(obj)["content"] = jsonContent(obj{"oneOf": []obj{ref("Error"), ref("ValidationError")}})
			}
		}
	}
	return doc
}
