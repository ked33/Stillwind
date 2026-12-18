package main

import (
	"fmt"
	"github.com/dop251/goja"
	"testing"
)

func TestNativeVueRefTemplateAndEventsSerialize(t *testing.T) {
	vm := goja.New()
	vm.Set("Plugins", map[string]any{})
	vm.RunString("globalThis.setInterval = () => 1; globalThis.clearInterval = () => {};")
	if err := registerNativePluginComponents(vm); err != nil {
		t.Fatal(err)
	}
	result, err := vm.RunString(`const count=Vue.ref(2); const doubled=Vue.computed(()=>count.value*2); const render=__stillwindNativeVue.compile('<div><input v-model="count" /><button @click="count++">{{ doubled }}</button></div>'); __stillwindNativeVue.serialize(render(Vue.proxyRefs({count,doubled}),[]));`)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := parseNativeComponent(result.Export())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(spec.Root.Children[0].Children[0].Props["modelValue"]) != "2" {
		t.Fatalf("unexpected template model: %#v", spec)
	}
	if !validNativeComponentTestEvent(spec.Root.Children[0].Children[1].Props["onClick"]) {
		t.Fatal("event handler was not retained as an ID")
	}
}

func TestNativeVueRuntimeIsLazyAndUsesOfficialCompiler(t *testing.T) {
	vm := goja.New()
	vm.Set("Plugins", map[string]any{})
	if err := registerNativePluginComponents(vm); err != nil {
		t.Fatal(err)
	}
	value, err := vm.RunString(`Object.getOwnPropertyDescriptor(globalThis,'Vue').get !== undefined`)
	if err != nil || !value.ToBoolean() {
		t.Fatal("Vue eagerly initialized", err)
	}
	value, err = vm.RunString(`typeof Vue.createRenderer === 'function' && typeof Vue.compile === 'function' && typeof Vue.watchEffect === 'function'`)
	if err != nil || !value.ToBoolean() {
		t.Fatal("official Vue APIs missing", err)
	}
}

func validNativeComponentTestEvent(value any) bool { s, ok := value.(string); return ok && s != "" }

func TestNativeComponentRejectsUnsupportedOrOversizedTrees(t *testing.T) {
	if _, err := parseNativeComponent(map[string]any{"id": "test", "root": map[string]any{"type": "iframe"}}); err == nil {
		t.Fatal("unsupported component accepted")
	}
	node := nativeComponentNode{Type: "Text", Text: "hello"}
	for i := 0; i < 22; i++ {
		node = nativeComponentNode{Type: "div", Children: []nativeComponentNode{node}}
	}
	if _, err := parseNativeComponent(nativeComponentSpec{ID: "test", Root: node}); err == nil {
		t.Fatal("unbounded nesting accepted")
	}
}
