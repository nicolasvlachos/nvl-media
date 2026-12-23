// Command apicatalog records exported Service and LinkSigner methods from Go AST.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type method struct {
	Receiver  string `json:"receiver"`
	Name      string `json:"name"`
	Signature string `json:"signature"`
	File      string `json:"file"`
}

func main() {
	check := flag.Bool("check", false, "fail if catalog differs from source")
	flag.Parse()
	methods, e := serviceMethods("media")
	must(e)
	writeCatalog("docs/service-api.json", methods, *check)
	writeCatalog("docs/http-api.json", httpmedia.APIEndpoints(), *check)
	writeCatalog("docs/openapi.json", openAPI(), *check)
	writeCatalog("docs/laravel-openapi.json", laravelOpenAPI(), *check)
	writeCatalog("docs/client-openapi.json", clientOpenAPI(), *check)
}
func serviceMethods(dir string) ([]method, error) {
	files, e := filepath.Glob(filepath.Join(dir, "*.go"))
	if e != nil {
		return nil, e
	}
	fs := token.NewFileSet()
	methods := []method{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(fs, name, nil, 0)
		if e != nil {
			return nil, e
		}
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Recv == nil || !d.Name.IsExported() {
				continue
			}
			var recv bytes.Buffer
			if e = format.Node(&recv, fs, d.Recv.List[0].Type); e != nil {
				return nil, e
			}
			r := recv.String()
			if r != "*Service" && r != "*LinkSigner" && r != "OwnerHandle" && r != "SlotHandle" {
				continue
			}
			var sig bytes.Buffer
			if e = format.Node(&sig, fs, d.Type); e != nil {
				return nil, e
			}
			methods = append(methods, method{strings.TrimPrefix(r, "*"), d.Name.Name, strings.TrimPrefix(sig.String(), "func"), filepath.Base(name)})
		}
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("run from repository root")
	}
	sort.Slice(methods, func(i, j int) bool {
		if methods[i].Receiver == methods[j].Receiver {
			return methods[i].Name < methods[j].Name
		}
		return methods[i].Receiver < methods[j].Receiver
	})

	return methods, nil
}
func writeCatalog(path string, v any, check bool) {
	b, e := json.MarshalIndent(v, "", "  ")
	must(e)
	b = append(b, '\n')
	if check {
		current, e := os.ReadFile(path)
		must(e)
		if !bytes.Equal(b, current) {
			must(fmt.Errorf("catalog %s stale; run make api", path))
		}
		return
	}
	must(os.WriteFile(path, b, 0644))
}

func must(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
