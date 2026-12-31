package agentconfig

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

var (
	ErrProviderCopyName     = errors.New("valid source and target provider names are required")
	ErrProviderCopySource   = errors.New("source provider not found")
	ErrProviderCopyConflict = errors.New("target provider already exists")
)

func CopyProviderConfig(configPath, source, target string, includeAuth bool) error {
	source, target = strings.TrimSpace(source), strings.TrimSpace(target)
	if source == "" || target == "" || target == "__proto__" || strings.Contains(target, "${") || strings.IndexFunc(target, unicode.IsControl) >= 0 {
		return ErrProviderCopyName
	}
	if strings.EqualFold(source, target) {
		return ErrProviderCopyConflict
	}
	path := strings.TrimSpace(configPath)
	layers := []ConfigLayer{{Path: path, Present: true}}
	current := GetGlobalConfig()
	if current != nil && current.ConfigMergeMode == MergeModeOn && current.isLayerPath(path) && !IsExplicitConfigPath(path) {
		path = routeConfigWritePath(path, "providers.items."+target)
		layers = slices.Clone(current.ConfigLayers)
	}
	paths := []string{path}
	for _, layer := range layers {
		if layer.Present && !layer.ReadOnly {
			paths = append(paths, layer.Path)
		}
	}
	unlock := LockConfigFileWriteAll(paths...)
	return updateConfigFileDocumentLocked(path, configDocumentWriteOptions{}, func(_ *yaml.Node, root *yaml.Node) error {
		items, err := providerCopyItems(layers)
		if err != nil {
			return err
		}
		if _, _, exists := findFoldKey(items, target); exists {
			return ErrProviderCopyConflict
		}
		provider, ok := items[source].(map[string]any)
		if !ok {
			return ErrProviderCopySource
		}
		filterProviderCopy(provider, includeAuth)
		var node yaml.Node
		if err := node.Encode(provider); err != nil {
			return err
		}
		destination := root
		for _, key := range []string{"providers", "items"} {
			if child := mappingValue(destination, key); child != nil && child.Kind != yaml.MappingNode {
				return errors.New("provider destination must be a mapping")
			}
			destination = ensureChildMapping(destination, key)
		}
		if mappingValue(destination, target) != nil {
			return ErrProviderCopyConflict
		}
		upsertYAMLMappingValue(destination, target, &node)
		return nil
	}, unlock)
}

func filterProviderCopy(provider map[string]any, includeAuth bool) {
	for key, value := range provider {
		field := foldKey(key)
		if field == "account" {
			delete(provider, key)
		}
		if includeAuth {
			continue
		}
		switch field {
		case "api_key", "api_keys", "api_key_ref", "auth_mode", "auth_ref", "account_auth_ref":
			delete(provider, key)
		case "headers":
			headers, _ := value.(map[string]any)
			maps.DeleteFunc(headers, func(header string, _ any) bool {
				switch foldKey(header) {
				case "authorization", "proxy-authorization", "x-api-key", "api-key", "cookie":
					return true
				}
				return false
			})
		}
	}
}

func providerCopyItems(layers []ConfigLayer) (map[string]any, error) {
	document, err := readLayeredDocument(layers, false)
	if err != nil {
		return nil, err
	}
	merged, err := mergeWithPresets(document.MergedYAML, false)
	if err != nil {
		return nil, err
	}
	values := document.Merged
	if merged != nil {
		values, err = yamlToMergeMap(merged)
		if err != nil {
			return nil, err
		}
	}
	providers, _ := values["providers"].(map[string]any)
	items, _ := providers["items"].(map[string]any)
	return items, nil
}
