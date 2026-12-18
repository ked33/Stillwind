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
	result, err := vm.RunString(`const count=Vue.ref(2); const doubled=Vue.computed(()=>count.value*2); const Component={setup(){return {count,doubled}},render:__stillwindNativeVue.compile('<div><input v-model="count" /><button @click="count++">{{ doubled }}</button></div>')}; __stillwindNativeVue.serialize(Vue.h(Component));`)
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
	if !validNativeComponentTestEvent(spec.Root.Children[0].Children[0].Props["onUpdate:modelValue"]) {
		t.Fatal("input model update handler was not retained")
	}
}

func TestNativeVueModelEditsUpdateReactiveStateAndRedraw(t *testing.T) {
	vm := goja.New()
	vm.RunString(`globalThis.Plugins={__UpdateComponent:async()=>true,__CloseComponent:async()=>true};`)
	if err := registerNativePluginComponents(vm); err != nil {
		t.Fatal(err)
	}
	result, err := vm.RunString(`let requestCount=0;const snapshots=[];Plugins.__ShowComponent=async spec=>{snapshots.push(spec);const input=spec.root.children[0].children[0];return ++requestCount===1?{event:input.props['onUpdate:modelValue'],values:{[input.props.key]:5}}:{closed:true}};const edited=Vue.ref(2),doubled=Vue.computed(()=>edited.value*2);const app=Vue.createApp({setup(){return{edited,doubled}},template:'<div><input v-model="edited"/><span>{{ doubled }}</span></div>'});app.mount();app.closed.then(()=>({value:edited.value,initial:snapshots[0].root.children[0].children[0].props.modelValue,final:snapshots[1].root.children[0].children[0].props.modelValue,text:snapshots[1].root.children[0].children[1].text}));`)
	if err != nil {
		t.Fatal(err)
	}
	promise, ok := result.Export().(*goja.Promise)
	if !ok || promise.State() != goja.PromiseStateFulfilled {
		t.Fatalf("model interaction did not complete: %#v", result.Export())
	}
	values := promise.Result().Export().(map[string]any)
	if fmt.Sprint(values["initial"]) != "2" || fmt.Sprint(values["final"]) != "5" || fmt.Sprint(values["value"]) != "5" || values["text"] != "10" {
		t.Fatalf("model interaction did not redraw: %#v", values)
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
