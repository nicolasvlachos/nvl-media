//go:build ignore

// Print a deterministic review baseline for the three publishable modules.
// Use go run internal/scripts/compatibility.go from the checkout root with GOWORK=off.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
)

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	for _, dir := range []string{".", "adapters/laravel", "adapters/s3"} {
		exports(dir)
	}
	for _, step := range postgres.Migrations() {
		fmt.Println("migration", step.Name)
	}
	files, err := filepath.Glob("media/database/postgres/migrations/*.sql")
	must(err)
	for _, file := range append(files, "docs/http-api.json", "docs/openapi.json", "docs/laravel-openapi.json", "docs/client-openapi.json") {
		data, err := os.ReadFile(file)
		must(err)
		if strings.HasSuffix(file, "openapi.json") {
			var doc map[string]any
			must(json.Unmarshal(data, &doc))
			delete(doc["info"].(map[string]any), "version")
			data, err = json.Marshal(doc)
			must(err)
		}
		fmt.Printf("sha256 %s %x\n", file, sha256.Sum256(data))
	}
}

func exports(dir string) {
	cmd := exec.Command("go", "list", "-mod=readonly", "-export", "-deps", "-json=ImportPath,Export,DepOnly,Name", "./...")
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	must(err)
	decoder := json.NewDecoder(bytes.NewReader(out))
	paths := map[string]string{}
	var names []string
	for decoder.More() {
		var p struct {
			ImportPath, Export, Name string
			DepOnly                  bool
		}
		must(decoder.Decode(&p))
		paths[p.ImportPath] = p.Export
		// Test-only folders have no export data.
		if !p.DepOnly && p.Export != "" && p.Name != "main" && !strings.Contains(p.ImportPath+"/", "/internal/") {
			names = append(names, p.ImportPath)
		}
	}
	sort.Strings(names)
	reader := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) { return os.Open(paths[path]) })
	for _, path := range names {
		p, err := reader.Import(path)
		must(err)
		fmt.Println("package", path, p.Name())
		q := func(other *types.Package) string {
			if other == p {
				return ""
			}
			return other.Path()
		}
		for _, name := range p.Scope().Names() {
			obj := p.Scope().Lookup(name)
			if !obj.Exported() {
				continue
			}
			switch v := obj.(type) {
			case *types.Const:
				fmt.Println(types.ObjectString(v, q), "=", v.Val().ExactString())
			case *types.TypeName:
				n, ok := v.Type().(*types.Named)
				if !ok || v.IsAlias() {
					fmt.Println(types.ObjectString(v, q))
					continue
				}
				if fields, ok := n.Underlying().(*types.Struct); ok {
					fmt.Printf("type %s struct comparable=%t\n", name, types.Comparable(n))
					for i := 0; i < fields.NumFields(); i++ {
						f := fields.Field(i)
						if f.Exported() {
							fmt.Printf("  %s %s embedded=%t %q\n", f.Name(), types.TypeString(f.Type(), q), f.Embedded(), fields.Tag(i))
						}
					}
				} else {
					fmt.Println(types.ObjectString(v, q))
				}
				var methods []string
				for i := 0; i < n.NumMethods(); i++ {
					m := n.Method(i)
					if m.Exported() {
						methods = append(methods, types.ObjectString(m, q))
					}
				}
				sort.Strings(methods)
				for _, m := range methods {
					fmt.Println(m)
				}
			default:
				fmt.Println(types.ObjectString(v, q))
			}
		}
	}
}
