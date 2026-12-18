package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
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

	input, err := json.Marshal(argument)
	if err != nil {
		return nil, fmt.Errorf("%s 只接受可表示为 JSON 的 YAML 字段", hook)
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	vm := goja.New()
	stopInterrupt := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	defer stopInterrupt()
	if err := vm.Set("__stillwindConfig", string(input)); err != nil {
		return nil, err
	}
	if _, err := vm.RunScript("plugin.js", string(script)); err != nil {
		return nil, scriptExecutionError(ctx, hook)
	}
	result, err := vm.RunString(hook + "(JSON.parse(__stillwindConfig))")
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
