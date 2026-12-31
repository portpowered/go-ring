// Package tolerantjson decodes a JSON document without the values that its model cannot hold.
package tolerantjson

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/portpowered/go-ring/internal/ringerrors"
)

const (
	jsonArrayPathSuffix  = "[]"
	jsonDynamicPathLabel = "*"
)

// tolerantDecoder removes the parts of a JSON document that a wire model cannot decode, so that one
// value in an unexpected format does not cost the caller the whole document.
type tolerantDecoder struct {
	unread map[string]struct{}
}

// Decode decodes data without the values that T cannot hold, and returns the paths of those values.
// A path holds declared field names only, never a value. It returns an internal server error when
// nothing could be saved, or when required reports true for a path that was left out.
func Decode[T any](data []byte, required func(path string) bool) (*T, []string, error) {
	var result T

	err := json.Unmarshal(data, &result)
	if err == nil {
		return &result, nil, nil
	}

	readable, unread, ok := decodeReadable[T](data)
	if !ok || slices.ContainsFunc(unread, required) {
		return nil, nil, ringerrors.NewInternalServerError("failed to decode response", err)
	}

	return readable, unread, nil
}

func decodeReadable[T any](data []byte) (*T, []string, bool) {
	accepts := func(candidate json.RawMessage) bool {
		var target T

		return json.Unmarshal(candidate, &target) == nil
	}
	decoder := &tolerantDecoder{unread: make(map[string]struct{})}

	readable, ok := decoder.prune(data, modelPosition{path: "", model: reflect.TypeFor[T]()}, accepts)
	if !ok {
		return nil, nil, false
	}

	var decoded T
	if json.Unmarshal(readable, &decoded) != nil {
		return nil, nil, false
	}

	return &decoded, slices.Sorted(maps.Keys(decoder.unread)), true
}

// prune returns value without the parts that accepts refuses, or false when none of it is usable.
func (d *tolerantDecoder) prune(
	value json.RawMessage,
	at modelPosition,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	if accepts(value) {
		return value, true
	}

	var object map[string]json.RawMessage
	if json.Unmarshal(value, &object) == nil && accepts(json.RawMessage(`{}`)) {
		return d.pruneObject(object, at, accepts)
	}

	var array []json.RawMessage
	if json.Unmarshal(value, &array) == nil && accepts(json.RawMessage(`[]`)) {
		return d.pruneArray(array, at, accepts)
	}

	d.unread[at.path] = struct{}{}

	return nil, false
}

func (d *tolerantDecoder) pruneObject(
	object map[string]json.RawMessage,
	at modelPosition,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	kept := make(map[string]json.RawMessage, len(object))

	for name, value := range object {
		readable, ok := d.prune(value, at.field(name), func(candidate json.RawMessage) bool {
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
	at modelPosition,
	accepts func(json.RawMessage) bool,
) (json.RawMessage, bool) {
	kept := make([]json.RawMessage, 0, len(array))

	for _, value := range array {
		readable, ok := d.prune(value, at.element(), func(candidate json.RawMessage) bool {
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

// modelPosition is a place in a document, with the wire model that describes it. The model is nil
// where the schema describes nothing.
type modelPosition struct {
	path  string
	model reflect.Type
}

func (p modelPosition) element() modelPosition {
	next := modelPosition{path: p.path + jsonArrayPathSuffix, model: nil}
	if model := p.dereferenced(); model != nil && model.Kind() == reflect.Slice {
		next.model = model.Elem()
	}

	return next
}

// field names a key only when the model declares it. Any other key comes from the account's data
// and may identify it, so the path shows a placeholder.
func (p modelPosition) field(name string) modelPosition {
	next := modelPosition{path: jsonDynamicPathLabel, model: nil}

	if model := p.dereferenced(); model != nil {
		if model.Kind() == reflect.Map {
			next.model = model.Elem()
		} else if declared, found := declaredField(model, name); found {
			next = modelPosition{path: name, model: declared}
		}
	}

	if p.path != "" {
		next.path = p.path + "." + next.path
	}

	return next
}

func (p modelPosition) dereferenced() reflect.Type {
	model := p.model
	for model != nil && model.Kind() == reflect.Pointer {
		model = model.Elem()
	}

	return model
}

func declaredField(model reflect.Type, name string) (reflect.Type, bool) {
	if model.Kind() != reflect.Struct {
		return nil, false
	}

	for i := range model.NumField() {
		field := model.Field(i)

		tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if tag == name && tag != "-" {
			return field.Type, true
		}
	}

	return nil, false
}
