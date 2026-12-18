package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func (library *profileLibrary) editCopy(expected, label string, edit func(*yaml.Node) error) error {
	if expected == "" || expected != library.current() {
		return errors.New("请重新选择要编辑的配置")
	}
	doc, err := openProfileDocument(expected)
	if err != nil {
		return err
	}
	if err := edit(doc.Content[0]); err != nil {
		return err
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := validateProfileYAML(data); err != nil {
		return err
	}
	return library.addGeneratedCopy(data, label)
}

func sequence(root *yaml.Node, name string) (*yaml.Node, error) {
	node := yamlField(root, name)
	if node == nil {
		node = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendYAMLField(root, name, node)
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s 必须为列表", name)
	}
	return node, nil
}

func ruleFromConnection(rows controllerConnections, id, kind string) (string, error) {
	for _, c := range rows.Connections {
		if c.ID == "" || c.ID != strings.TrimSpace(id) {
			continue
		}
		var value string
		switch kind {
		case "DOMAIN", "DOMAIN-SUFFIX":
			value = c.Metadata.Host
			if value == "" {
				value = c.Metadata.SniffHost
			}
		case "IP-CIDR", "IP-CIDR6":
			value = c.Metadata.DestinationIP
		case "PROCESS-NAME":
			value = c.Metadata.Process
		case "PROCESS-PATH":
			value = c.Metadata.ProcessPath
		default:
			return "", errors.New("从连接提取时请选择域名、IP 或进程类型")
		}
		if value != "" {
			return value, nil
		}
		break
	}
	return "", errors.New("未找到对应连接或该字段为空，请先刷新连接")
}

func buildRule(kind, value, policy string) (string, error) {
	kind = strings.ToUpper(strings.TrimSpace(kind))
	value, policy = strings.TrimSpace(value), strings.TrimSpace(policy)
	if value == "" || policy == "" || strings.ContainsAny(value+policy, ",\r\n") {
		return "", errors.New("规则条件和策略不能为空或包含逗号、换行")
	}
	switch kind {
	case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
		if strings.ContainsAny(value, " /:") {
			return "", errors.New("请输入域名，不含协议、端口或路径")
		}
	case "IP-CIDR", "IP-CIDR6", "SRC-IP-CIDR":
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			ip, err := netip.ParseAddr(value)
			if err != nil || ip.Zone() != "" {
				return "", errors.New("无效的 IP 或 CIDR")
			}
			prefix = netip.PrefixFrom(ip, ip.BitLen())
		}
		if kind != "SRC-IP-CIDR" {
			kind = "IP-CIDR"
			if prefix.Addr().Is6() {
				kind = "IP-CIDR6"
			}
		}
		value = prefix.Masked().String()
	case "IP-ASN", "SRC-IP-ASN":
		if _, err := strconv.ParseUint(value, 10, 32); err != nil {
			return "", errors.New("ASN 应为正整数")
		}
	case "DST-PORT", "SRC-PORT":
		if port, err := strconv.ParseUint(value, 10, 16); err != nil || port == 0 {
			return "", errors.New("端口应为 1–65535")
		}
	case "GEOIP", "GEOSITE", "PROCESS-NAME", "PROCESS-PATH", "RULE-SET", "NETWORK":
	default:
		return "", errors.New("不支持的规则类型")
	}
	return strings.Join([]string{kind, value, policy}, ","), nil
}

func editRule(root *yaml.Node, number, action, text string) error {
	rules, err := sequence(root, "rules")
	if err != nil {
		return err
	}
	rows := rules.Content
	index := 0
	if number != "" || action != "insert" {
		n, err := strconv.Atoi(number)
		if err != nil || n < 1 || n > len(rows) {
			return errors.New("请输入有效的规则序号")
		}
		index = n-1
	}
	item := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
	switch action {
	case "insert":
		rows = append(rows, nil)
		copy(rows[index+1:], rows[index:])
		rows[index] = item
	case "replace":
		rows[index] = item
	case "delete":
		rows = append(rows[:index], rows[index+1:]...)
	case "up", "down":
		to := index+1
		if action == "up" {
			to = index-1
		}
		if to < 0 || to >= len(rows) {
			return errors.New("规则已位于边界")
		}
		rows[index], rows[to] = rows[to], rows[index]
	default:
		return errors.New("未知规则操作")
	}
	rules.Content = rows
	return nil
}

func mergeSettings(root, patch *yaml.Node, depth int) error {
	if depth > 32 || root.Kind != yaml.MappingNode || patch.Kind != yaml.MappingNode {
		return errors.New("混入必须为映射，嵌套不超过 32 层")
	}
	seen := make(map[string]bool)
	for i := 0; i < len(patch.Content); i += 2 {
		key, val := patch.Content[i], patch.Content[i+1]
		if key.Kind != yaml.ScalarNode || seen[key.Value] || key.Value == "<<" {
			return errors.New("混入键必须唯一且不能是 YAML 合并键")
		}
		seen[key.Value] = true
		old := yamlField(root, key.Value)
		if old == nil {
			appendYAMLField(root, key.Value, val)
		} else if old.Kind == yaml.MappingNode && val.Kind == yaml.MappingNode {
			if err := mergeSettings(old, val, depth+1); err != nil {
				return err
			}
		} else {
			*old = *val
		}
	}
	return nil
}

func upsertGroup(root *yaml.Node, name, kind, members, target, interval string) error {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, ",\r\n") {
		return errors.New("请填写有效的策略组名称")
	}
	var nodes []string
	for _, entry := range strings.Split(members, ",") {
		member := strings.TrimSpace(entry)
		if member == "" || member == name {
			return errors.New("成员不能为空或引用当前组")
		}
		nodes = append(nodes, member)
	}
	settings := map[string]any{"name": name, "type": kind, "proxies": nodes}
	switch kind {
	case "select", "relay":
	case "url-test", "fallback", "load-balance":
		seconds, err := strconv.Atoi(interval)
		if err != nil || seconds < 1 {
			return errors.New("请填写正整数检查间隔")
		}
		if !strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "http://") {
			return errors.New("请填写 HTTP(S) 测速 URL")
		}
		settings["url"], settings["interval"] = target, seconds
	default:
		return errors.New("不支持的策略组类型")
	}
	groups, err := sequence(root, "proxy-groups")
	if err != nil {
		return err
	}
	var group yaml.Node
	if err := group.Encode(settings); err != nil {
		return err
	}
	for i, old := range groups.Content {
		if old.Kind != yaml.MappingNode {
			return errors.New("策略组格式无效")
		}
		if id := yamlField(old, "name"); id != nil && id.Value == name {
			groups.Content[i] = &group
			return nil
		}
	}
	groups.Content = append(groups.Content, &group)
	return nil
}

func previewRouting(path, start string) (string, error) {
	doc, err := openProfileDocument(path)
	if err != nil {
		return "", err
	}
	rows, err := sequence(doc.Content[0], "rules")
	if err != nil {
		return "", err
	}
	if len(rows.Content) == 0 {
		return "当前没有规则", nil
	}
	if start == "" {
		start = "1"
	}
	n, err := strconv.Atoi(start)
	if err != nil || n < 1 || n > len(rows.Content) {
		return "", errors.New("规则序号超出范围")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "共 %d 条", len(rows.Content))
	for i := n-1; i < min(n+49, len(rows.Content)); i++ {
		fmt.Fprintf(&out, "\n%d · %s", i+1, rows.Content[i].Value)
	}
	return out.String(), nil
}

func editProxyNode(root *yaml.Node, name, action, text string) error {
	name = strings.TrimSpace(name)
	nodes, err := sequence(root, "proxies")
	if err != nil {
		return err
	}
	index := -1
	for i, item := range nodes.Content {
		if field := yamlField(item, "name"); field != nil && field.Value == name {
			index = i
			break
		}
	}
	if action == "delete" {
		if index < 0 {
			return errors.New("未找到指定节点")
		}
		if groups := yamlField(root, "proxy-groups"); groups != nil {
			for _, group := range groups.Content {
				if members := yamlField(group, "proxies"); members != nil {
					for _, member := range members.Content {
						if member.Value == name {
							return errors.New("节点仍被策略组引用，请先移除引用")
						}
					}
				}
			}
		}
		nodes.Content = append(nodes.Content[:index], nodes.Content[index+1:]...)
		return nil
	}
	doc, err := parseProfileYAML([]byte(text))
	if err != nil {
		return err
	}
	item := doc.Content[0]
	nodeName, nodeType := yamlField(item, "name"), yamlField(item, "type")
	if nodeName == nil || nodeType == nil || nodeName.Kind != yaml.ScalarNode ||
		nodeType.Kind != yaml.ScalarNode || strings.TrimSpace(nodeName.Value) == "" ||
		strings.TrimSpace(nodeType.Value) == "" {
		return errors.New("节点 YAML 必须包含 name 和 type")
	}
	if action == "replace" {
		if index < 0 || nodeName.Value != name {
			return errors.New("请选择现有节点，并在 YAML 中保留其名称")
		}
		nodes.Content[index] = item
		return nil
	}
	for _, existing := range nodes.Content {
		if field := yamlField(existing, "name"); field != nil && field.Value == nodeName.Value {
			return errors.New("节点名称已存在")
		}
	}
	nodes.Content = append(nodes.Content, item)
	return nil
}

func profileProxyNames(path string) (string, error) {
	doc, err := openProfileDocument(path)
	if err != nil {
		return "", err
	}
	var list strings.Builder
	if nodes := yamlField(doc.Content[0], "proxies"); nodes != nil && nodes.Kind == yaml.SequenceNode {
		for _, item := range nodes.Content {
			name, kind := yamlField(item, "name"), yamlField(item, "type")
			if name != nil && kind != nil {
				fmt.Fprintf(&list, "%s  [%s]\n", name.Value, kind.Value)
			}
		}
	}
	if list.Len() == 0 {
		return "配置没有内联节点", nil
	}
	return list.String(), nil
}
