package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/dop251/goja"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func sanitizeNativePluginHTML(source, rawOptions string) (string, error) {
	if len(source) > 1<<20 {
		return "", errors.New("HTML 内容超过 1 MiB")
	}
	var options struct {
		AllowedTags         []string `json:"ALLOWED_TAGS"`
		ForbiddenTags       []string `json:"FORBID_TAGS"`
		AllowedAttributes   []string `json:"ALLOWED_ATTR"`
		ForbiddenAttributes []string `json:"FORBID_ATTR"`
		KeepContent         *bool    `json:"KEEP_CONTENT"`
	}
	if len(rawOptions) > 64<<10 || json.Unmarshal([]byte(rawOptions), &options) != nil {
		return "", errors.New("HTML 清理参数无效")
	}
	allowedTags := make(map[string]bool)
	for _, name := range options.AllowedTags {
		allowedTags[strings.ToLower(name)] = true
	}
	allowedAttrs := make(map[string]bool)
	for _, name := range options.AllowedAttributes {
		allowedAttrs[strings.ToLower(name)] = true
	}
	forbiddenTags := map[string]bool{"script": true, "style": true, "iframe": true, "object": true, "embed": true, "link": true, "meta": true, "base": true, "svg": true, "math": true, "template": true}
	for _, name := range options.ForbiddenTags {
		forbiddenTags[strings.ToLower(name)] = true
	}
	forbiddenAttrs := map[string]bool{"srcdoc": true, "srcset": true, "style": true}
	for _, name := range options.ForbiddenAttributes {
		forbiddenAttrs[strings.ToLower(name)] = true
	}
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(source), context)
	if err != nil {
		return "", err
	}
	count := 0
	var clean func(*html.Node, int) ([]*html.Node, error)
	clean = func(node *html.Node, depth int) ([]*html.Node, error) {
		count++
		if count > 4096 || depth > 32 {
			return nil, errors.New("HTML 内容过深或节点过多")
		}
		if node.Type == html.CommentNode || node.Type == html.DoctypeNode {
			return nil, nil
		}
		if node.Type != html.ElementNode {
			return []*html.Node{node}, nil
		}
		tag := strings.ToLower(node.Data)
		if forbiddenTags[tag] {
			return nil, nil
		}
		children := []*html.Node{}
		for child := node.FirstChild; child != nil; {
			next := child.NextSibling
			node.RemoveChild(child)
			parsed, err := clean(child, depth+1)
			if err != nil {
				return nil, err
			}
			children = append(children, parsed...)
			child = next
		}
		if len(allowedTags) > 0 && !allowedTags[tag] {
			if options.KeepContent != nil && !*options.KeepContent {
				return nil, nil
			}
			return children, nil
		}
		for _, child := range children {
			node.AppendChild(child)
		}
		attrs := node.Attr[:0]
		for _, attr := range node.Attr {
			key := strings.ToLower(attr.Key)
			if strings.HasPrefix(key, "on") || strings.HasPrefix(key, "v-") || strings.HasPrefix(key, "@") || strings.HasPrefix(key, ":") || forbiddenAttrs[key] || len(allowedAttrs) > 0 && !allowedAttrs[key] && !strings.HasPrefix(key, "data-") && !strings.HasPrefix(key, "aria-") {
				continue
			}
			switch key {
			case "href", "src", "action", "formaction", "poster", "background", "xlink:href":
				compact := strings.Map(func(r rune) rune {
					if unicode.IsSpace(r) || unicode.IsControl(r) {
						return -1
					}
					return r
				}, attr.Val)
				link, err := url.Parse(compact)
				if err != nil || link.Scheme != "" && link.Scheme != "http" && link.Scheme != "https" && link.Scheme != "mailto" && link.Scheme != "tel" {
					continue
				}
			}
			attrs = append(attrs, attr)
		}
		node.Attr = attrs
		return []*html.Node{node}, nil
	}
	var output bytes.Buffer
	for _, node := range nodes {
		parsed, err := clean(node, 0)
		if err != nil {
			return "", err
		}
		for _, node := range parsed {
			if err := html.Render(&output, node); err != nil {
				return "", err
			}
		}
	}
	return output.String(), nil
}

func registerNativePluginHTML(vm *goja.Runtime) error {
	if err := vm.Set("__nativeSanitizeHTML", sanitizeNativePluginHTML); err != nil {
		return err
	}
	_, err := vm.RunString(`(()=>{const sanitize=__nativeSanitizeHTML;Plugins.DOMPurify={sanitize:(source,options={})=>sanitize(String(source),JSON.stringify(options)),isSupported:true};globalThis.DOMPurify=Plugins.DOMPurify;delete globalThis.__nativeSanitizeHTML})()`)
	return err
}
