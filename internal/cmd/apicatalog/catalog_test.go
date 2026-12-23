package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestGeneratedContractsMatchSource(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	methods, err := serviceMethods(filepath.Join(root, "media"))
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) < 30 {
		t.Fatalf("missing service operations: %d", len(methods))
	}
	seen := map[string]bool{}
	for _, m := range methods {
		k := m.Receiver + "." + m.Name
		if seen[k] || !strings.HasSuffix(m.File, ".go") || !strings.HasPrefix(m.Signature, "(") {
			t.Fatalf("invalid method %+v", m)
		}
		seen[k] = true
	}
	for _, required := range []string{"Service.For", "OwnerHandle.Slot", "SlotHandle.Replace", "SlotHandle.Conversion", "Service.SearchLibrary", "Service.UploadAndAttach", "Service.CompleteMultipart", "Service.RunNext", "Service.RetryJob", "LinkSigner.Open"} {
		if !seen[required] {
			t.Fatalf("missing %s", required)
		}
	}
	for name, value := range map[string]any{"service-api.json": methods, "http-api.json": httpmedia.APIEndpoints(), "openapi.json": openAPI(), "laravel-openapi.json": laravelOpenAPI(), "client-openapi.json": clientOpenAPI()} {
		want, err := os.ReadFile(filepath.Join(root, "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), name)
		writeCatalog(dst, value, false)
		writeCatalog(dst, value, true)
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s stale, run make api", name)
		}
	}
	if _, err = serviceMethods(t.TempDir()); err == nil {
		t.Fatal("empty catalog accepted")
	}
}
func TestOpenAPIRoutesSchemasAndMultipart(t *testing.T) {
	document := openAPI()
	paths := document["paths"].(obj)
	operations := map[string]bool{}
	for _, r := range httpmedia.APIEndpoints() {
		p, ok := paths[r.Path].(obj)
		if !ok {
			t.Fatalf("missing %s", r.Path)
		}
		operation, ok := p[strings.ToLower(r.Method)].(obj)
		if !ok {
			t.Fatalf("missing %s %s", r.Method, r.Path)
		}
		id := operation["operationId"].(string)
		if operations[id] || operation["x-nvl-mutation-guard-required"] != r.Mutates {
			t.Fatalf("invalid operation %s", id)
		}
		operations[id] = true
		if operation["requestBody"] != nil {
			content := operation["requestBody"].(obj)["content"].(obj)
			_, form := content["multipart/form-data"]
			expected := id == "upload" || id == "replaceSource"
			if form != expected {
				t.Fatalf("multipart schema for %s: %v", id, form)
			}
			if form {
				schema := content["multipart/form-data"].(obj)["schema"].(obj)
				props := schema["properties"].(obj)
				if props["file"].(obj)["format"] != "binary" || schema["additionalProperties"] != false {
					t.Fatalf("unsafe form schema for %s", id)
				}
			}
		}
	}
	if len(operations) != 21 {
		t.Fatalf("operation count %d", len(operations))
	}
	// Round-trip maps and walk every reference in the actual JSON representation.
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var decoded obj
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if reference, ok := x["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/components/schemas/") {
					t.Fatalf("unexpected ref %s", reference)
				}
				name := strings.TrimPrefix(reference, "#/components/schemas/")
				if document["components"].(obj)["schemas"].(obj)[name] == nil {
					t.Fatalf("dangling ref %s", reference)
				}
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(decoded)
}

func TestLaravel403Contracts(t *testing.T) {
	for _, variant := range []struct {
		name string
		doc  obj
		web  bool
	}{
		{"standalone", openAPI(), false}, {"laravel", laravelOpenAPI(), true},
	} {
		t.Run(variant.name, func(t *testing.T) {
			for _, rt := range httpmedia.APIEndpoints() {
				op := variant.doc["paths"].(obj)[rt.Path].(obj)[strings.ToLower(rt.Method)].(obj)
				schema := op["responses"].(obj)["403"].(obj)["content"].(obj)["application/json"].(obj)["schema"].(obj)
				if variant.web && rt.Mutates {
					branches := schema["oneOf"].([]obj)
					if len(branches) != 2 || branches[0]["$ref"] != ref("Error")["$ref"] || branches[1]["$ref"] != ref("LaravelCSRFError")["$ref"] {
						t.Fatal(rt)
					}
				} else if schema["$ref"] != ref("Error")["$ref"] {
					t.Fatal(rt)
				}
			}
		})
	}
}
