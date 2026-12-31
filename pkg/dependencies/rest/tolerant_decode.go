package rest

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
)

const (
	jsonArrayPathSuffix  = "[]"
	jsonDynamicPathLabel = "*"
)

// schemaFieldName matches the snake_case names that Ring gives its fields. Any other key may be an
// identifier from the account, so a reported path never repeats it.
var schemaFieldName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// tolerantDecoder removes the parts of a JSON document that a wire model cannot decode, so that one
// value in an unexpected format does not cost the caller the whole document.
type tolerantDecoder struct {
	unread map[string]struct{}
}

// decodeReadableFields decodes data into result without the values that result's model cannot hold, and
// returns the paths of those values. A path holds field names only, never a value. It fails when
// nothing could be saved.
func decodeReadableFields[T any](data []byte, result *T) ([]string, bool) {
	accepts := func(candidate json.RawMessage) bool {
		var target T

		return json.Unmarshal(candidate, &target) == nil
	}
	decoder := &tolerantDecoder{unread: make(map[string]struct{})}

	readable, ok := decoder.prune(data, "", accepts)
	if !ok {
		return nil, false
	}

	var decoded T
	if json.Unmarshal(readable, &decoded) != nil {
		return nil, false
	}

	*result = decoded

	return slices.Sorted(maps.Keys(decoder.unread)), true
}

// prune returns value without the parts that accepts refuses, or false when none of it is usable.
func (d *tolerantDecoder) prune(
	value json.RawMessage,
	path string,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	if accepts(value) {
		return value, true
	}

	var object map[string]json.RawMessage
	if json.Unmarshal(value, &object) == nil && accepts(json.RawMessage(`{}`)) {
		return d.pruneObject(object, path, accepts)
	}

	var array []json.RawMessage
	if json.Unmarshal(value, &array) == nil && accepts(json.RawMessage(`[]`)) {
		return d.pruneArray(array, path, accepts)
	}

	d.unread[path] = struct{}{}

	return nil, false
}

func (d *tolerantDecoder) pruneObject(
	object map[string]json.RawMessage,
	path string,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	kept := make(map[string]json.RawMessage, len(object))

	for name, value := range object {
		readable, ok := d.prune(value, fieldPath(path, name), func(candidate json.RawMessage) bool {
			wrapped, err := json.Marshal(map[string]json.RawMessage{name: candidate})

			return err == nil && accepts(wrapped)
		})
		if ok {
			kept[name] = readable
		}
	}

	return remarshal(kept, accepts)
}

func (d *tolerantDecoder) pruneArray(
	array []json.RawMessage,
	path string,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	kept := make([]json.RawMessage, 0, len(array))

	for _, value := range array {
		readable, ok := d.prune(value, path+jsonArrayPathSuffix, func(candidate json.RawMessage) bool {
			wrapped, err := json.Marshal([]json.RawMessage{candidate})

			return err == nil && accepts(wrapped)
		})
		if ok {
			kept = append(kept, readable)
		}
	}

	return remarshal(kept, accepts)
}

func remarshal(kept any, accepts func(json.RawMessage) bool) (json.RawMessage, bool) {
	readable, err := json.Marshal(kept)

	return readable, err == nil && accepts(readable)
}

func fieldPath(parent, name string) string {
	if !schemaFieldName.MatchString(name) {
		name = jsonDynamicPathLabel
	}

	if parent == "" {
		return name
	}

	return parent + "." + name
}
