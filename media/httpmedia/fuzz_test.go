package httpmedia

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func FuzzPatch(f *testing.F) {
	for _, s := range []string{`{}`, `{"tags":["x"]}`, `{"tags":null,"metadata":{"X":"\\u0102"}}`, `{"translations":{"el":{"title":"\ud83c\udf31"}}}`, `{"metadata":{"x":"a","x":"b"}}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 65536 {
			return
		}
		var p, q media.MetadataPatch
		names := []string{"tags", "filename", "metadata", "translations"}
		if decodeObject([]byte(s), &p, names...) == nil {
			b, err := json.Marshal(p)
			if err != nil || decodeObject(b, &q, names...) != nil || !reflect.DeepEqual(p, q) {
				t.Fatal("unstable round trip")
			}
		}
	})
}

func FuzzETag(f *testing.F) {
	for _, s := range []string{`"v1"`, `W/"v1"`, `"v1","v2"`, `*`, `"one,two", W/"v1"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8192 {
			return
		}
		if matchesEntityTag(s, `"v1"`, false) && !matchesEntityTag(s, `"v1"`, true) {
			t.Fatal("strong match must be weak match")
		}
	})
}
