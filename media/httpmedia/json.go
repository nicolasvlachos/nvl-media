package httpmedia

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/nicolasvlachos/nvl-media/media"
)

// decodeObject is shared by JSON routes and JSON-valued form fields.
// Typed decoding checks syntax, shape and unknown members. A second token
// pass catches information encoding/json normally discards or merges.
func decodeObject(data []byte, out any, nullable ...string) error {
	data = bytes.Trim(data, " \t\r\n")
	if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) {
		return media.ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil || d.InputOffset() != int64(len(data)) || !pairedSurrogates(data) {
		return media.ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	_, isMap := out.(*map[string]string)
	if !validJSONValue(d, isMap, false, nullable) {
		return media.ErrInvalid
	}
	return nil
}

// After syntax validation each Unicode escape contains four hex digits.
// Skip escaped backslashes so literal text such as "\\ud800" remains valid.
func pairedSurrogates(data []byte) bool {
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code >= 0xdc00 || i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func validJSONValue(d *json.Decoder, isMap, allowNull bool, nullable []string) bool {
	token, err := d.Token()
	if err != nil {
		return false
	}
	switch token {
	case nil:
		return allowNull
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			k, err := d.Token()
			name, ok := k.(string)
			if err != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
			// DTO names are lowercase ASCII. Do not fold user metadata or
			// language keys. A translation value is itself a typed object.
			if !isMap {
				for _, c := range name {
					if c > 127 || c >= 'A' && c <= 'Z' {
						return false
					}
				}
			}
			childMap := !isMap && (name == "metadata" || name == "translations")
			if !validJSONValue(d, childMap, slices.Contains(nullable, name), nil) {
				return false
			}
		}
	case json.Delim('['):
		for d.More() {
			if !validJSONValue(d, false, false, nil) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}
