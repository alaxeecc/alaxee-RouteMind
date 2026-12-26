package main

// Mihomo's /proxies omits a node's server and port. For IDM failure
// attribution, read the endpoints from the generated Clash Party config and
// its local proxy-provider files. Nothing here is logged or persisted.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
)

type NodeEndpoint struct {
	Server string
	Port   int
}

type endpointItem struct {
	Name   string
	Server string
	Port   int
	Valid  bool
}

const (
	maxEndpointFileBytes     = 64 << 20
	maxEndpointProviderDepth = 3
)

// NodeEndpoints returns node name → [server, port] for the Clash Party
// configuration currently served by this controller. Missing or unreadable
// config data returns an error so the caller fails closed instead of guessing
// endpoints from the controller's incomplete /proxies response.
func (c *Ctl) NodeEndpoints() (map[string]NodeEndpoint, error) {
	if c == nil || c.configPath == nil {
		return nil, errors.New("未找到 Clash Party 生成配置路径")
	}
	path := c.configPath()
	if path == "" {
		return nil, errors.New("未找到 Clash Party 生成配置路径")
	}
	nodes := make(map[string]NodeEndpoint)
	conflicts := make(map[string]bool)
	if err := collectEndpointFile(path, 0, make(map[string]bool), nodes, conflicts); err != nil {
		return nil, err
	}
	return nodes, nil
}

func collectEndpointFile(path string, depth int, seen map[string]bool, nodes map[string]NodeEndpoint, conflicts map[string]bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if seen[abs] {
		return nil
	}
	seen[abs] = true
	data, err := readEndpointFile(abs)
	if err != nil {
		if depth > 0 {
			return nil
		}
		return err
	}
	items, providers, err := parseEndpointDocument(data)
	if err != nil {
		if depth > 0 {
			return nil
		}
		return err
	}
	for _, item := range items {
		if !item.Valid || item.Name == "" || item.Server == "" {
			continue
		}
		endpoint := NodeEndpoint{Server: item.Server, Port: item.Port}
		if conflicts[item.Name] {
			continue
		}
		if previous, ok := nodes[item.Name]; ok && previous != endpoint {
			delete(nodes, item.Name)
			conflicts[item.Name] = true
			continue
		}
		nodes[item.Name] = endpoint
	}
	if depth >= maxEndpointProviderDepth {
		return nil
	}
	dir := filepath.Dir(abs)
	for _, provider := range providers {
		providerPath := provider
		if !filepath.IsAbs(providerPath) {
			providerPath = filepath.Join(dir, providerPath)
		}
		_ = collectEndpointFile(providerPath, depth+1, seen, nodes, conflicts)
	}
	return nil
}

func readEndpointFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxEndpointFileBytes {
		return nil, fmt.Errorf("%s is too large", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxEndpointFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxEndpointFileBytes {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return data, nil
}

func parseEndpointDocument(data []byte) ([]endpointItem, []string, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil, errors.New("empty config")
	}
	if trimmed[0] == '{' {
		return parseJSONEndpointDocument(trimmed)
	}
	return parseYAMLEndpointDocument(string(data))
}

func parseJSONEndpointDocument(data []byte) ([]endpointItem, []string, error) {
	var doc struct {
		Proxies        []map[string]json.RawMessage          `json:"proxies"`
		ProxyProviders map[string]map[string]json.RawMessage `json:"proxy-providers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, err
	}
	var items []endpointItem
	for _, entry := range doc.Proxies {
		if entry == nil {
			continue
		}
		item := endpointItem{}
		item.Name, _ = jsonStringField(entry["name"])
		item.Server, _ = jsonStringField(entry["server"])
		if port, ok := jsonPortField(entry["port"]); ok {
			item.Port = port
			item.Valid = item.Name != "" && item.Server != "" && port > 0 && port <= 65535
		}
		items = append(items, item)
	}
	var providers []string
	for _, provider := range doc.ProxyProviders {
		if path, ok := jsonStringField(provider["path"]); ok && path != "" {
			providers = append(providers, path)
		}
	}
	return items, providers, nil
}

func jsonStringField(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func jsonPortField(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	switch v := value.(type) {
	case float64:
		if v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	case string:
		port, err := strconv.Atoi(strings.TrimSpace(v))
		return port, err == nil
	}
	return 0, false
}

func yamlIndent(line string) (int, error) {
	indent := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			indent++
		case '\t':
			return 0, errors.New("tab indentation")
		default:
			return indent, nil
		}
	}
	return indent, nil
}

func skipYAMLBlank(lines []string, i int) int {
	for i < len(lines) {
		trimmed := strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			break
		}
		i++
	}
	return i
}

func skipYAMLBlock(lines []string, i int) int {
	for i < len(lines) {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			indent, err := yamlIndent(line)
			// A block sequence may sit at the same indentation as its key,
			// including column zero (common for top-level "rules:").
			if err != nil || (indent == 0 && !isYAMLListItem(trimmed)) {
				break
			}
		}
		i++
	}
	return i
}

func parseYAMLEndpointDocument(text string) ([]endpointItem, []string, error) {
	lines := strings.Split(text, "\n")
	var items []endpointItem
	var providers []string
	seenProxies, seenProviders := false, false
	for i := 0; i < len(lines); {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}
		indent, err := yamlIndent(line)
		if err != nil {
			return nil, nil, err
		}
		if indent != 0 {
			return nil, nil, errors.New("unexpected YAML indentation")
		}
		if trimmed == "---" || trimmed == "..." {
			i++
			continue
		}
		key, value, ok := splitYAMLKeyValue(trimmed)
		if !ok {
			return nil, nil, errors.New("invalid top-level YAML key")
		}
		i++
		switch key {
		case "proxies":
			if seenProxies {
				return nil, nil, errors.New("duplicate proxies block")
			}
			seenProxies = true
			if rest := yamlHeaderValue(value); rest != "" {
				if rest == "[]" || rest == "null" || rest == "~" {
					continue
				}
				return nil, nil, errors.New("inline proxies block is unsupported")
			}
			parsed, next, err := parseYAMLProxiesBlock(lines, i)
			if err != nil {
				return nil, nil, err
			}
			items = append(items, parsed...)
			i = next
		case "proxy-providers":
			if seenProviders {
				return nil, nil, errors.New("duplicate proxy-providers block")
			}
			seenProviders = true
			if rest := yamlHeaderValue(value); rest != "" {
				if rest == "{}" || rest == "null" || rest == "~" {
					continue
				}
				return nil, nil, errors.New("inline proxy-providers block is unsupported")
			}
			parsed, next, err := parseYAMLProvidersBlock(lines, i)
			if err != nil {
				return nil, nil, err
			}
			providers = append(providers, parsed...)
			i = next
		default:
			i = skipYAMLBlock(lines, i)
		}
	}
	return items, providers, nil
}

func yamlHeaderValue(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "#") {
		return ""
	}
	return value
}

func parseYAMLProxiesBlock(lines []string, start int) ([]endpointItem, int, error) {
	var items []endpointItem
	var current endpointItem
	itemIndent, propIndent := -1, -1
	flowItem := false
	haveItem := false
	flush := func() {
		if haveItem && current.Valid {
			items = append(items, current)
		}
		current = endpointItem{}
		propIndent = -1
		flowItem = false
		haveItem = false
	}
	i := skipYAMLBlank(lines, start)
	if i >= len(lines) {
		return items, i, nil
	}
	for i < len(lines) {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}
		indent, err := yamlIndent(line)
		if err != nil {
			return nil, i, err
		}
		if indent == 0 {
			if itemIndent < 0 {
				if !isYAMLListItem(trimmed) {
					break
				}
			} else if itemIndent != 0 || !isYAMLListItem(trimmed) {
				break
			}
		}
		if itemIndent < 0 {
			if !isYAMLListItem(trimmed) {
				return nil, i, errors.New("proxies is not a YAML list")
			}
			itemIndent = indent
		}
		if indent == itemIndent {
			if !isYAMLListItem(trimmed) {
				return nil, i, errors.New("unexpected item in proxies list")
			}
			flush()
			haveItem = true
			contentStart := itemIndent + 1
			if contentStart < len(line) && line[contentStart] == ' ' {
				for contentStart < len(line) && line[contentStart] == ' ' {
					contentStart++
				}
			}
			content := line[contentStart:]
			if strings.TrimSpace(content) == "" {
				i++
				continue
			}
			if strings.HasPrefix(strings.TrimSpace(content), "{") {
				fields, err := parseFlowMapFields(content)
				if err != nil {
					return nil, i, err
				}
				flowItem = true
				applyEndpointFields(fields, &current)
				i++
				continue
			}
			propIndent = contentStart
			key, value, ok := splitYAMLKeyValue(content)
			if !ok {
				return nil, i, errors.New("invalid YAML proxy property")
			}
			if err := applyEndpointProperty(key, value, &current); err != nil {
				return nil, i, err
			}
			i++
			continue
		}
		if !haveItem {
			return nil, i, errors.New("YAML proxy property outside item")
		}
		if flowItem {
			return nil, i, errors.New("multiline flow map is unsupported")
		}
		if propIndent < 0 {
			propIndent = indent
		}
		if indent == propIndent {
			key, value, ok := splitYAMLKeyValue(trimmed)
			if !ok {
				return nil, i, errors.New("invalid YAML proxy property")
			}
			if err := applyEndpointProperty(key, value, &current); err != nil {
				return nil, i, err
			}
		} else if indent < propIndent {
			return nil, i, errors.New("invalid YAML proxy indentation")
		}
		i++
	}
	flush()
	return items, i, nil
}

func isYAMLListItem(trimmed string) bool {
	return trimmed == "-" || strings.HasPrefix(trimmed, "- ")
}

func applyEndpointProperty(key, value string, item *endpointItem) error {
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key != "name" && key != "server" && key != "port" {
		return nil
	}
	if value == "" {
		return nil
	}
	scalar, err := parseYAMLScalar(value)
	if err != nil {
		return err
	}
	switch key {
	case "name":
		item.Name = scalar
	case "server":
		item.Server = scalar
	case "port":
		port, err := strconv.Atoi(strings.TrimSpace(scalar))
		if err != nil {
			return err
		}
		item.Port = port
	}
	item.Valid = item.Name != "" && item.Server != "" && item.Port > 0 && item.Port <= 65535
	return nil
}

func applyEndpointFields(fields map[string]string, item *endpointItem) {
	item.Name = fields["name"]
	item.Server = fields["server"]
	if port, err := strconv.Atoi(strings.TrimSpace(fields["port"])); err == nil {
		item.Port = port
	}
	item.Valid = item.Name != "" && item.Server != "" && item.Port > 0 && item.Port <= 65535
}

func parseYAMLProvidersBlock(lines []string, start int) ([]string, int, error) {
	var providers []string
	providerIndent, propIndent := -1, -1
	inFlow := false
	i := skipYAMLBlank(lines, start)
	if i >= len(lines) {
		return providers, i, nil
	}
	for i < len(lines) {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}
		indent, err := yamlIndent(line)
		if err != nil {
			return nil, i, err
		}
		if indent == 0 {
			break
		}
		if providerIndent < 0 {
			if isYAMLListItem(trimmed) {
				return nil, i, errors.New("proxy-providers is not a mapping")
			}
			providerIndent = indent
		}
		if indent == providerIndent {
			if isYAMLListItem(trimmed) {
				return nil, i, errors.New("unexpected list item in proxy-providers")
			}
			propIndent = -1
			inFlow = false
			_, value, ok := splitYAMLKeyValue(trimmed)
			if !ok {
				return nil, i, errors.New("invalid proxy-provider entry")
			}
			rest := yamlHeaderValue(value)
			if rest == "" || rest == "null" || rest == "~" {
				i++
				continue
			}
			if strings.HasPrefix(rest, "{") {
				fields, err := parseFlowMapFields(rest)
				if err != nil {
					return nil, i, err
				}
				inFlow = true
				if path := fields["path"]; path != "" {
					providers = append(providers, path)
				}
				i++
				continue
			}
			// A scalar provider definition has no path.
			i++
			continue
		}
		if inFlow {
			return nil, i, errors.New("multiline flow map is unsupported")
		}
		if propIndent < 0 {
			propIndent = indent
		}
		if indent == propIndent {
			key, value, ok := splitYAMLKeyValue(trimmed)
			if !ok {
				return nil, i, errors.New("invalid proxy-provider property")
			}
			if key == "path" && yamlHeaderValue(value) != "" {
				scalar, err := parseYAMLScalar(value)
				if err != nil {
					return nil, i, err
				}
				if scalar != "" {
					providers = append(providers, scalar)
				}
			}
		} else if indent < propIndent {
			return nil, i, errors.New("invalid proxy-provider indentation")
		}
		i++
	}
	return providers, i, nil
}

func splitYAMLKeyValue(s string) (string, string, bool) {
	pos := -1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			end, err := skipQuotedScalar(s, i)
			if err != nil {
				return "", "", false
			}
			i = end - 1
		case ':':
			pos = i
		}
		if pos >= 0 {
			break
		}
	}
	if pos < 0 {
		return "", "", false
	}
	keyRaw := strings.TrimSpace(s[:pos])
	value := strings.TrimSpace(s[pos+1:])
	if keyRaw == "" {
		return "", "", false
	}
	key, err := parseYAMLScalar(keyRaw)
	if err != nil || key == "" {
		return "", "", false
	}
	return key, value, true
}

func skipQuotedScalar(s string, start int) (int, error) {
	if start >= len(s) || (s[start] != '\'' && s[start] != '"') {
		return 0, errors.New("not a quoted scalar")
	}
	quote := s[start]
	for i := start + 1; i < len(s); i++ {
		if quote == '"' {
			if s[i] == '\\' {
				i++
				if i >= len(s) {
					return 0, errors.New("unfinished escape")
				}
				continue
			}
			if s[i] == '"' {
				return i + 1, nil
			}
			continue
		}
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, errors.New("unfinished quoted scalar")
}

func parseYAMLScalar(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	switch s[0] {
	case '"', '\'':
		end, err := skipQuotedScalar(s, 0)
		if err != nil {
			return "", err
		}
		if end > len(s) {
			return "", errors.New("invalid quoted scalar")
		}
		rest := strings.TrimSpace(s[end:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("trailing text after quoted scalar")
		}
		if s[0] == '\'' {
			return strings.ReplaceAll(s[1:end-1], "''", "'"), nil
		}
		return unquoteYAMLDouble(s[:end])
	default:
		for i := 0; i < len(s); i++ {
			if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
				s = strings.TrimSpace(s[:i])
				break
			}
		}
		if s == "null" || s == "~" {
			return "", nil
		}
		return s, nil
	}
}

func unquoteYAMLDouble(quoted string) (string, error) {
	if len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
		return "", errors.New("invalid double-quoted scalar")
	}
	var out strings.Builder
	for i := 1; i < len(quoted)-1; i++ {
		c := quoted[i]
		if c != '\\' {
			out.WriteByte(c)
			continue
		}
		i++
		if i >= len(quoted)-1 {
			return "", errors.New("unfinished escape")
		}
		switch quoted[i] {
		case '"', '\\', '/':
			out.WriteByte(quoted[i])
		case '0':
			out.WriteByte(0)
		case 'a':
			out.WriteByte('\a')
		case 'b':
			out.WriteByte('\b')
		case 't':
			out.WriteByte('\t')
		case 'n':
			out.WriteByte('\n')
		case 'v':
			out.WriteByte('\v')
		case 'f':
			out.WriteByte('\f')
		case 'r':
			out.WriteByte('\r')
		case 'e':
			out.WriteByte(0x1b)
		case ' ':
			out.WriteByte(' ')
		case 'N':
			out.WriteRune('\u0085')
		case '_':
			out.WriteRune('\u00a0')
		case 'L':
			out.WriteRune('\u2028')
		case 'P':
			out.WriteRune('\u2029')
		case 'x', 'u', 'U':
			digits := 2
			if quoted[i] == 'u' {
				digits = 4
			} else if quoted[i] == 'U' {
				digits = 8
			}
			if i+digits >= len(quoted) {
				return "", errors.New("unfinished unicode escape")
			}
			value, err := strconv.ParseUint(quoted[i+1:i+1+digits], 16, 32)
			if err != nil {
				return "", err
			}
			i += digits
			r := rune(value)
			if utf16.IsSurrogate(r) {
				if i+6 < len(quoted) && quoted[i+1] == '\\' && quoted[i+2] == 'u' {
					low, err := strconv.ParseUint(quoted[i+3:i+7], 16, 32)
					if err == nil {
						r = utf16.DecodeRune(r, rune(low))
						i += 6
					}
				}
				if utf16.IsSurrogate(r) {
					return "", errors.New("invalid unicode escape")
				}
			}
			out.WriteRune(r)
		default:
			return "", errors.New("unsupported escape")
		}
	}
	return out.String(), nil
}

func parseFlowMapFields(raw string) (map[string]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s[0] != '{' {
		return nil, errors.New("flow map must start with {")
	}
	closeAt, err := matchingBrace(s, 0)
	if err != nil {
		return nil, err
	}
	rest := strings.TrimSpace(s[closeAt+1:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, errors.New("trailing text after flow map")
	}
	inner := s[1:closeAt]
	entries, err := splitFlowTopLevel(inner, ',')
	if err != nil {
		return nil, err
	}
	fields := make(map[string]string)
	for _, entry := range entries {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		pos, err := findFlowColon(entry)
		if err != nil || pos < 0 {
			return nil, errors.New("invalid flow map entry")
		}
		key, err := parseYAMLScalar(entry[:pos])
		if err != nil || key == "" {
			return nil, errors.New("invalid flow map key")
		}
		valueRaw := strings.TrimSpace(entry[pos+1:])
		if valueRaw == "" {
			fields[key] = ""
			continue
		}
		if valueRaw[0] == '{' || valueRaw[0] == '[' {
			continue
		}
		value, err := parseYAMLScalar(valueRaw)
		if err != nil {
			return nil, err
		}
		fields[key] = value
	}
	return fields, nil
}

func matchingBrace(s string, start int) (int, error) {
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			end, err := skipQuotedScalar(s, i)
			if err != nil {
				return 0, err
			}
			i = end - 1
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i, nil
			}
			if depth < 0 {
				return 0, errors.New("unbalanced braces")
			}
		}
	}
	return 0, errors.New("unfinished flow map")
}

func splitFlowTopLevel(s string, sep byte) ([]string, error) {
	var out []string
	start, depth := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			end, err := skipQuotedScalar(s, i)
			if err != nil {
				return nil, err
			}
			i = end - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth < 0 {
				return nil, errors.New("unbalanced flow separators")
			}
		default:
			if s[i] == sep && depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, errors.New("unbalanced flow separators")
	}
	out = append(out, s[start:])
	return out, nil
}

func findFlowColon(s string) (int, error) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			end, err := skipQuotedScalar(s, i)
			if err != nil {
				return -1, err
			}
			i = end - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth < 0 {
				return -1, errors.New("unbalanced flow separators")
			}
		case ':':
			if depth == 0 {
				return i, nil
			}
		}
	}
	return -1, nil
}
