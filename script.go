package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/dop251/goja"
	"gopkg.in/yaml.v3"
)

const maxScriptBytes = 1 << 20

func generateProfile(ctx context.Context, path string, data []byte) ([]byte, error) {
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, errors.New("无法将 YAML 配置传给 onGenerate")
	}
	output, err := runScriptHook(ctx, path, "onGenerate", config)
	if err != nil {
		return nil, err
	}
	var generated map[string]any
	if err := yaml.Unmarshal(output, &generated); err != nil || len(generated) == 0 {
		return nil, errors.New("onGenerate 必须返回非空配置对象")
	}
	return yaml.Marshal(generated)
}

func runScriptHook(ctx context.Context, path, hook string, argument any) ([]byte, error) {
	input, err := json.Marshal(argument)
	if err != nil {
		return nil, fmt.Errorf("%s 只接受可表示为 JSON 的 YAML 字段", hook)
	}

	return runJavaScript(ctx, path, hook, string(input), false, false)
}

func runTaskScript(ctx context.Context, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("请输入本地 JavaScript 文件路径")
	}
	output, err := runJavaScript(ctx, path, "任务脚本", "", true, true)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult("任务已完成", output), nil
}

func summarizeScriptResult(text string, output []byte) string {
	if len(output) != 0 {
		result := string(output)
		runes := 0
		for offset := range result {
			if runes == 400 {
				result = result[:offset] + "…"
				break
			}
			runes++
		}
		text += " · " + result
	}
	return text
}

func runJavaScript(ctx context.Context, path, hook, input string, task, optionalResult bool) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	script, err := io.ReadAll(io.LimitReader(file, maxScriptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(script) > maxScriptBytes {
		return nil, errors.New("JavaScript 文件超过 1 MiB")
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	vm := goja.New()
	stopInterrupt := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	defer stopInterrupt()
	if err := registerPluginTools(vm); err != nil {
		return nil, err
	}
	var result goja.Value
	if task {
		result, err = vm.RunScript("task.js", "(async function(){\n"+string(script)+"\n})()")
	} else {
		if err := vm.Set("__stillwindConfig", input); err != nil {
			return nil, err
		}
		if _, err := vm.RunScript("plugin.js", string(script)); err != nil {
			return nil, scriptExecutionError(ctx, hook)
		}
		result, err = vm.RunString(hook + "(JSON.parse(__stillwindConfig))")
	}
	if err != nil {
		return nil, scriptExecutionError(ctx, hook)
	}
	if object, ok := result.(*goja.Object); ok && object.ExportType() == reflect.TypeFor[*goja.Promise]() {
		promise := object.Export().(*goja.Promise)
		switch promise.State() {
		case goja.PromiseStateFulfilled:
			result = promise.Result()
		case goja.PromiseStateRejected:
			return nil, fmt.Errorf("%s Promise 执行失败", hook)
		default:
			return nil, fmt.Errorf("%s Promise 尚未完成", hook)
		}
	}
	if err := vm.Set("__stillwindResult", result); err != nil {
		return nil, err
	}
	encoded, err := vm.RunString("JSON.stringify(__stillwindResult)")
	if err != nil {
		return nil, scriptExecutionError(ctx, hook)
	}
	if goja.IsUndefined(encoded) {
		if optionalResult {
			return nil, nil
		}
		return nil, fmt.Errorf("%s 必须返回一个值", hook)
	}
	output := encoded.String()
	if len(output) > maxProfileBytes {
		return nil, fmt.Errorf("%s 输出超过 8 MiB", hook)
	}
	return []byte(output), nil
}

func scriptExecutionError(ctx context.Context, hook string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("JavaScript 执行失败，请检查脚本语法和 %s 定义", hook)
}

func processSubscription(ctx context.Context, path string, data []byte) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("需要非空的 Mihomo YAML 配置")
	}
	fields := root.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		if fields[i].Value != "proxies" {
			continue
		}
		original := fields[i+1]
		var proxies []map[string]any
		if err := original.Decode(&proxies); err != nil {
			return nil, errors.New("无法读取订阅的内联节点")
		}
		if proxies == nil {
			proxies = []map[string]any{}
		}
		output, err := runScriptHook(ctx, path, "onSubscribe", proxies)
		if err != nil {
			return nil, err
		}
		var result yaml.Node
		if err := yaml.Unmarshal(output, &result); err != nil || len(result.Content) != 1 || result.Content[0].Kind != yaml.SequenceNode {
			return nil, errors.New("onSubscribe 必须返回节点数组")
		}
		for _, proxy := range result.Content[0].Content {
			if proxy.Kind != yaml.MappingNode {
				return nil, errors.New("onSubscribe 返回的节点必须是对象")
			}
		}
		anchor := original.Anchor
		*original = *result.Content[0]
		original.Anchor = anchor
		return yaml.Marshal(&root)
	}
	return data, nil
}

func validatePluginScript(data []byte) error {
	if _, err := goja.Compile("plugin.js", string(data), false); err != nil {
		return errors.New("插件不是有效的 JavaScript 脚本")
	}
	return nil
}

func registerPluginTools(vm *goja.Runtime) error {
	normalize := func(input string) string {
		s := strings.Join(strings.Fields(input), "")
		s = strings.NewReplacer("-", "+", "_", "/").Replace(s)
		return s + strings.Repeat("=", (4-len(s)%4)%4)
	}
	api := map[string]any{
		"normalizeBase64": normalize,
		"base64Encode": func(s string) string {
			return base64.StdEncoding.EncodeToString([]byte(s))
		},
		"base64UrlEncode": func(s string) string {
			return base64.RawURLEncoding.EncodeToString([]byte(s))
		},
		"base64Decode": func(s string) (string, error) {
			data, err := base64.StdEncoding.DecodeString(normalize(s))
			return strings.ToValidUTF8(string(data), "�"), err
		},
		"parseYaml": func(s string) (string, error) {
			var value any
			if err := yaml.Unmarshal([]byte(s), &value); err != nil {
				return "", err
			}
			data, err := json.Marshal(value)
			return string(data), err
		},
		"encodeYaml": func(s string) (string, error) {
			var value any
			if err := json.Unmarshal([]byte(s), &value); err != nil {
				return "", err
			}
			data, err := yaml.Marshal(value)
			return string(data), err
		},
	}
	if err := vm.Set("__pluginTools", api); err != nil {
		return err
	}
	_, err := vm.RunString(`
		((tools) => {
			const stringify = value => tools.encodeYaml(JSON.stringify(value));
			globalThis.Plugins = {
				normalizeBase64: tools.normalizeBase64,
				base64Encode: tools.base64Encode,
				base64UrlEncode: tools.base64UrlEncode,
				base64Decode: tools.base64Decode,
				stringifyNoFolding: stringify,
				YAML: {parse: text => JSON.parse(tools.parseYaml(text)), stringify}
			};
			globalThis.window = globalThis;
		})(__pluginTools);
		delete globalThis.__pluginTools;
	`)
	return err
}
