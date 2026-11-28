package grafana

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"sort"
)

func decodeGrafanaDashboard(raw []byte) (map[string]interface{}, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value := make(map[string]interface{})
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra interface{}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("dashboard contains multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

func cloneGrafanaDashboard(value map[string]interface{}) (map[string]interface{}, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return decodeGrafanaDashboard(raw)
}

func dashboardForGrafanaInit(value map[string]interface{}) map[string]interface{} {
	clone := maps.Clone(value)
	clone["id"] = nil
	return clone
}

func dashboardResourceForGrafanaInit(value map[string]interface{}, namespace, name, folderUID string) (map[string]interface{}, error) {
	clone, err := cloneGrafanaDashboard(value)
	if err != nil {
		return nil, err
	}
	spec, ok := clone["spec"].(map[string]interface{})
	if !ok {
		return nil, grafanaInvalidArgsErr(errors.New("grafana dashboard resource spec must be an object"))
	}
	annotations := make(map[string]interface{})
	if metadata, ok := clone["metadata"].(map[string]interface{}); ok {
		if source, ok := metadata["annotations"].(map[string]interface{}); ok {
			if message, exists := source["grafana.app/message"]; exists {
				annotations["grafana.app/message"] = message
			}
		}
	}
	if folderUID != "" {
		annotations["grafana.app/folder"] = folderUID
	}
	return map[string]interface{}{
		"apiVersion": grafanaDashboardV2API,
		"kind":       "Dashboard",
		"metadata": map[string]interface{}{
			"name": name, "namespace": namespace, "annotations": annotations,
		},
		"spec": spec,
	}, nil
}

func dashboardForGrafanaDump(value map[string]interface{}) (map[string]interface{}, error) {
	clone, err := cloneGrafanaDashboard(value)
	if err != nil {
		return nil, err
	}
	clone["id"] = nil
	clone["version"] = json.Number("1")
	clone["author"] = grafanaDashboardAuthor
	clone["license"] = grafanaDashboardLicense
	if templating, ok := clone["templating"].(map[string]interface{}); ok {
		if list, ok := templating["list"].([]interface{}); ok {
			for _, item := range list {
				if variable, ok := item.(map[string]interface{}); ok {
					variable["current"] = map[string]interface{}{}
				}
			}
		}
	}
	return clone, nil
}

type compactJSONNode struct {
	inline      []byte // populated iff scalar or bounded compact container
	depth       int    // container nesting depth (0 for scalars, >=1 for containers)
	isMap       bool
	isSlice     bool
	encodedKeys [][]byte
	children    []*compactJSONNode
}

// marshalGrafanaDashboard renders canonical compact JSON in O(N) time by
// computing bounded inline candidates bottom-up before writing.
func marshalGrafanaDashboard(value map[string]interface{}) ([]byte, error) {
	root, err := buildCompactJSONNode(value)
	if err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	writeCompactJSONNode(&buffer, root, 0)
	buffer.WriteByte('\n')
	return buffer.Bytes(), nil
}

func buildCompactJSONNode(value interface{}) (*compactJSONNode, error) {
	switch typed := value.(type) {
	case map[string]interface{}:
		return buildCompactJSONMap(typed)
	case []interface{}:
		return buildCompactJSONSlice(typed)
	default:
		inline, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return &compactJSONNode{inline: inline, depth: 0}, nil
	}
}

func buildCompactJSONMap(typed map[string]interface{}) (*compactJSONNode, error) {
	keys := make([]string, 0, len(typed))
	for key := range typed {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	node := &compactJSONNode{
		isMap:       true,
		encodedKeys: make([][]byte, len(keys)),
		children:    make([]*compactJSONNode, len(keys)),
	}
	maxChildDepth := 0
	canInline := true
	inlineLen := 2 // "{}"
	for i, key := range keys {
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		child, err := buildCompactJSONNode(typed[key])
		if err != nil {
			return nil, err
		}
		node.encodedKeys[i] = encodedKey
		node.children[i] = child
		if child.depth > maxChildDepth {
			maxChildDepth = child.depth
		}
		if canInline {
			if child.inline == nil {
				canInline = false
			} else {
				if i > 0 {
					inlineLen++ // ","
				}
				inlineLen += len(encodedKey) + 1 + len(child.inline)
				if inlineLen > maxGrafanaInlineLength {
					canInline = false
				}
			}
		}
	}
	node.depth = maxChildDepth + 1
	if canInline && node.depth <= maxGrafanaInlineDepth {
		buf := make([]byte, 0, inlineLen)
		buf = append(buf, '{')
		for i := range keys {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf = append(buf, node.encodedKeys[i]...)
			buf = append(buf, ':')
			buf = append(buf, node.children[i].inline...)
		}
		buf = append(buf, '}')
		node.inline = buf
	}
	return node, nil
}

func buildCompactJSONSlice(typed []interface{}) (*compactJSONNode, error) {
	node := &compactJSONNode{
		isSlice:  true,
		children: make([]*compactJSONNode, len(typed)),
	}
	maxChildDepth := 0
	canInline := true
	inlineLen := 2 // "[]"
	for i, item := range typed {
		child, err := buildCompactJSONNode(item)
		if err != nil {
			return nil, err
		}
		node.children[i] = child
		if child.depth > maxChildDepth {
			maxChildDepth = child.depth
		}
		if canInline {
			if child.inline == nil {
				canInline = false
			} else {
				if i > 0 {
					inlineLen++ // ","
				}
				inlineLen += len(child.inline)
				if inlineLen > maxGrafanaInlineLength {
					canInline = false
				}
			}
		}
	}
	node.depth = maxChildDepth + 1
	if canInline && node.depth <= maxGrafanaInlineDepth {
		buf := make([]byte, 0, inlineLen)
		buf = append(buf, '[')
		for i, child := range node.children {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf = append(buf, child.inline...)
		}
		buf = append(buf, ']')
		node.inline = buf
	}
	return node, nil
}

func writeCompactJSONNode(buffer *bytes.Buffer, node *compactJSONNode, depth int) {
	if !node.isMap && !node.isSlice {
		buffer.Write(node.inline)
		return
	}
	if node.inline != nil && len(node.inline)+depth*2 <= maxGrafanaInlineLength {
		buffer.Write(node.inline)
		return
	}
	if node.isMap {
		buffer.WriteString("{\n")
		for index, child := range node.children {
			writeGrafanaJSONIndent(buffer, depth+1)
			buffer.Write(node.encodedKeys[index])
			buffer.WriteByte(':')
			writeCompactJSONNode(buffer, child, depth+1)
			if index+1 < len(node.children) {
				buffer.WriteByte(',')
			}
			buffer.WriteByte('\n')
		}
		writeGrafanaJSONIndent(buffer, depth)
		buffer.WriteByte('}')
		return
	}
	buffer.WriteString("[\n")
	for index, child := range node.children {
		writeGrafanaJSONIndent(buffer, depth+1)
		writeCompactJSONNode(buffer, child, depth+1)
		if index+1 < len(node.children) {
			buffer.WriteByte(',')
		}
		buffer.WriteByte('\n')
	}
	writeGrafanaJSONIndent(buffer, depth)
	buffer.WriteByte(']')
}

func writeGrafanaJSONIndent(buffer *bytes.Buffer, depth int) {
	for index := 0; index < depth; index++ {
		buffer.WriteString("  ")
	}
}
