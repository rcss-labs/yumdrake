package spec

import "go.yaml.in/yaml/v3"

// IsJobFile says whether data is a YAML mapping that declares this format's
// apiVersion and kind: Job. A caller that parses a file somebody else named
// uses it to keep the details of a parse of anything else (a key, an .env, a
// config file) to itself.
func IsJobFile(data []byte) bool {
	if len(data) > maxInputBytes {
		return false
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil || root.Kind != yaml.DocumentNode || len(root.Content) != 1 {
		return false
	}
	mapping := root.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return false
	}
	var version, kind string
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key, value := mapping.Content[i], mapping.Content[i+1]
		if key.Kind != yaml.ScalarNode || value.Kind != yaml.ScalarNode {
			continue
		}
		switch key.Value {
		case "apiVersion":
			version = value.Value
		case "kind":
			kind = value.Value
		}
	}
	return version == apiVersion && kind == "Job"
}
