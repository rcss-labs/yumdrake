package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"unicode/utf8"
)

// validateArgs checks arguments against the part of JSON Schema the tools use: type, enum, required, properties,
// additionalProperties false, items, integer bounds and string lengths. Messages name the property, never the value,
// because they go back to the model and into logs.
func validateArgs(schema, args json.RawMessage) error {
	var spec map[string]any
	if err := json.Unmarshal(schema, &spec); err != nil {
		return errors.New("the tool's schema is not valid JSON")
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil || dec.More() {
		return errors.New("arguments are not valid JSON")
	}
	return validateValue(spec, value, "arguments")
}

func validateValue(spec map[string]any, value any, path string) error {
	if want, ok := spec["type"].(string); ok {
		if err := checkType(want, value, path); err != nil {
			return err
		}
	}
	if options, ok := spec["enum"].([]any); ok {
		found := false
		for _, option := range options {
			if fmt.Sprint(option) == fmt.Sprint(plainValue(value)) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s is not one of the allowed values", path)
		}
	}
	switch v := value.(type) {
	case json.Number:
		return checkBounds(spec, v, path)
	case string:
		return checkLength(spec, v, path)
	case map[string]any:
		return checkObject(spec, v, path)
	case []any:
		if err := checkArraySize(spec, v, path); err != nil {
			return err
		}
		items, ok := spec["items"].(map[string]any)
		if !ok {
			return nil
		}
		for i, item := range v {
			if err := validateValue(items, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func plainValue(value any) any {
	if n, ok := value.(json.Number); ok {
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	return value
}

func checkType(want string, value any, path string) error {
	ok := false
	switch want {
	case "object":
		_, ok = value.(map[string]any)
	case "array":
		_, ok = value.([]any)
	case "string":
		_, ok = value.(string)
	case "boolean":
		_, ok = value.(bool)
	case "number":
		_, ok = value.(json.Number)
	case "integer":
		if n, isNumber := value.(json.Number); isNumber {
			f, err := n.Float64()
			ok = err == nil && f == math.Trunc(f) && !math.IsInf(f, 0)
		}
	default:
		ok = true
	}
	if !ok {
		return fmt.Errorf("%s must be of type %s", path, want)
	}
	return nil
}

func checkBounds(spec map[string]any, n json.Number, path string) error {
	f, err := n.Float64()
	if err != nil {
		return fmt.Errorf("%s is not a number", path)
	}
	if min, ok := spec["minimum"].(float64); ok && f < min {
		return fmt.Errorf("%s is below the minimum %v", path, min)
	}
	if max, ok := spec["maximum"].(float64); ok && f > max {
		return fmt.Errorf("%s is above the maximum %v", path, max)
	}
	return nil
}

func checkLength(spec map[string]any, s, path string) error {
	length := float64(utf8.RuneCountInString(s))
	if min, ok := spec["minLength"].(float64); ok && length < min {
		return fmt.Errorf("%s is shorter than %v characters", path, min)
	}
	if max, ok := spec["maxLength"].(float64); ok && length > max {
		return fmt.Errorf("%s is longer than %v characters", path, max)
	}
	return nil
}

func checkObject(spec map[string]any, obj map[string]any, path string) error {
	props, _ := spec["properties"].(map[string]any)
	if required, ok := spec["required"].([]any); ok {
		for _, name := range required {
			key, _ := name.(string)
			if _, present := obj[key]; !present {
				return fmt.Errorf("%s: required property %q is missing", path, key)
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		sub, known := props[key].(map[string]any)
		if !known {
			if extra, isBool := spec["additionalProperties"].(bool); isBool && !extra {
				return fmt.Errorf("%s: property %q is not allowed", path, key)
			}
			continue
		}
		if err := validateValue(sub, obj[key], path+"."+key); err != nil {
			return err
		}
	}
	return nil
}

func checkArraySize(spec map[string]any, items []any, path string) error {
	if min, ok := spec["minItems"].(float64); ok && float64(len(items)) < min {
		return fmt.Errorf("%s has fewer than %v items", path, min)
	}
	if max, ok := spec["maxItems"].(float64); ok && float64(len(items)) > max {
		return fmt.Errorf("%s has more than %v items", path, max)
	}
	if unique, _ := spec["uniqueItems"].(bool); unique {
		seen := make(map[string]bool, len(items))
		for _, item := range items {
			encoded, _ := json.Marshal(item)
			if seen[string(encoded)] {
				return fmt.Errorf("%s has duplicate items", path)
			}
			seen[string(encoded)] = true
		}
	}
	return nil
}
