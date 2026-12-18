package main

import (
	_ "embed"
	"github.com/dop251/goja"
	"strings"
)

//go:embed plugin-assets/vue-3.5.44.global.prod.js
var nativeVueRuntime string

func registerNativePluginComponents(vm *goja.Runtime) error {
	ready := false
	if err := vm.Set("__loadNativeVue", func() goja.Value {
		if !ready {
			if _, err := vm.RunString(`Object.defineProperty(globalThis,'document',{configurable:true,writable:true,value:undefined})`); err != nil {
				panic(vm.NewGoError(err))
			}
			definition := strings.Replace(nativeVueRuntime, "var Vue=function(", "globalThis.Vue=function(", 1)
			if _, err := vm.RunString(definition + "\n" + nativeVueRendererBootstrap); err != nil {
				panic(vm.NewGoError(err))
			}
			ready = true
		}
		return vm.Get("Vue")
	}); err != nil {
		return err
	}
	_, err := vm.RunString(`Object.defineProperty(globalThis,'Vue',{configurable:true,get(){return __loadNativeVue()},set(value){Object.defineProperty(globalThis,'Vue',{configurable:true,writable:true,value})}}); Plugins.ShowVue=(...args)=>{__loadNativeVue();return Plugins.ShowVue(...args)};Plugins.modal=(...args)=>{__loadNativeVue();return Plugins.modal(...args)};`)
	if err == nil {
		_, err = vm.RunString(`Object.defineProperty(globalThis,'document',{configurable:true,get(){__loadNativeVue();return globalThis.document},set(value){Object.defineProperty(globalThis,'document',{configurable:true,writable:true,value})}})`)
	}
	return err
}

const nativeVueRendererBootstrap = `
(() => {
  const mounts=new Set();let nextID=1,updating=false;
	Vue.vModelText={created(el,binding,vnode){el.props.modelValue=binding.value;el.props['onChange']=event=>{const value=event&&event.target?event.target.value:event;const update=vnode.props&&vnode.props['onUpdate:modelValue'];if(update)update(value)}},beforeUpdate(el,binding,vnode){el.props.modelValue=binding.value;el.props['onChange']=event=>{const value=event&&event.target?event.target.value:event;const update=vnode.props&&vnode.props['onUpdate:modelValue'];if(update)update(value)}}};
	Vue.vModelCheckbox=Vue.vModelSelect=Vue.vModelText;Vue.vModelDynamic=Vue.vModelText;Vue.vShow={beforeMount(el,binding){el.props.hidden=!binding.value},updated(el,binding){el.props.hidden=!binding.value}};
  const invalid=()=>{if(updating)return;updating=true;Promise.resolve().then(()=>{updating=false;for(const app of mounts)if(app.open&&app.waiting&&Plugins.__UpdateComponent)Plugins.__UpdateComponent(app.spec()).catch(()=>{})})};
  const node=(type,text='')=>({type,text,props:{},children:[],parent:null});
  const detach=child=>{if(child.parent){child.parent.children=child.parent.children.filter(item=>item!==child);child.parent=null}};
  const renderer=Vue.createRenderer({patchProp:(el,key,prev,next)=>{el.props[key]=next;invalid()},insert:(child,parent,anchor=null)=>{detach(child);child.parent=parent;const index=anchor?parent.children.indexOf(anchor):-1;if(index<0)parent.children.push(child);else parent.children.splice(index,0,child);invalid()},remove:child=>{detach(child);invalid()},createElement:type=>node(type),createText:text=>node('Text',text),createComment:()=>node('div'),setText:(el,text)=>{el.text=text;invalid()},setElementText:(el,text)=>{el.text=text;el.children=[];invalid()},parentNode:el=>el.parent,nextSibling:el=>el.parent?el.parent.children[el.parent.children.indexOf(el)+1]||null:null,querySelector:()=>null,setScopeId:()=>{},insertStaticContent:()=>{throw Error('Static HTML needs native Vue compiler without hoisting')}});
  const clean=(value,depth=0)=>{value=Vue.unref(value);if(depth>20)throw Error('Native component data exceeds 20 levels');if(typeof value==='function'||value===undefined)return undefined;if(Array.isArray(value))return value.map(item=>clean(item,depth+1));if(value&&typeof value==='object'){const output={};for(const[key,item]of Object.entries(value)){if(key.startsWith('__v_'))continue;const parsed=clean(item,depth+1);if(parsed!==undefined)output[key]=parsed}return output}return value};
  function serialize(el,app,path='root',budget={count:0}){if(++budget.count>512)throw Error('Native component tree exceeds 512 nodes');const props={key:String(el.props.key??el.props.name??path)};for(const[key,value]of Object.entries(el.props)){if(typeof value==='function'&&key.startsWith('on')){let callback=app.eventIDs.get(value);if(!callback){callback='event-'+nextID++;app.eventIDs.set(value,callback);app.handlers.set(callback,{fn:value,name:key,key:props.key})}props[key]=callback}else{const parsed=clean(value);if(parsed!==undefined)props[key]=parsed}}return {type:String(el.type),text:el.text||'',props,children:el.children.map((child,index)=>serialize(child,app,path+'.'+index,budget))}}
  function prepare(component,seen=new WeakSet()){if(component&&typeof component==='object'&&!seen.has(component)){seen.add(component);if(component.template&&!component.render)component.render=Vue.compile(component.template,{hoistStatic:false});for(const child of Object.values(component.components||{}))prepare(child,seen)}return component}
  function createApp(component,props={}){const container=node('div');const native=renderer.createApp(prepare(component),props);const app={id:'vue-'+nextID++,open:false,waiting:false,title:'',handlers:new Map(),eventIDs:new WeakMap(),native,container};native.config.compilerOptions={hoistStatic:false};native.config.errorHandler=error=>{app.lastError=error};app.spec=()=>{if(app.lastError)throw app.lastError;return{id:app.id,title:app.title,root:serialize(container,app)}};app.provide=(key,value)=>{native.provide(key,value);return app};app.use=(...args)=>{native.use(...args);return app};app.component=(...args)=>{native.component(...args);return app};app.config=native.config;app.unmount=()=>{if(!app.open)return;app.open=false;mounts.delete(app);native.unmount();if(Plugins.__CloseComponent)Plugins.__CloseComponent(app.id).catch(()=>{})};app.mount=target=>{if(app.open)return app.instance;app.open=true;mounts.add(app);app.instance=native.mount(container);if(target)target.__app=app;app.closed=(async()=>{try{while(app.open){await Vue.nextTick();app.waiting=true;const result=await Plugins.__ShowComponent(app.spec());app.waiting=false;if(result&&result.closed){app.unmount();return result}const handler=result&&app.handlers.get(result.event);if(handler){const value=result.values&&result.values[handler.key];const payload={value,values:result.values,target:{value,checked:!!value},preventDefault(){},stopPropagation(){}};await handler.fn(handler.name.startsWith('onUpdate:')?value:payload)}else if(result&&result.event==='close'){app.unmount();return result}}return {closed:true}}finally{app.waiting=false;app.unmount()}})();app.closed.catch(()=>{});return app.instance};return app}
  const originalH=Vue.h;Vue.createApp=createApp;Vue.render=(vnode,target)=>{if(target.__app)target.__app.unmount();if(vnode){const app=createApp({render:()=>vnode});app.mount(target)}};
  const ids=new Map();function domElement(type){const el=node(type);el.__nativeDOM=true;el.style={};el.dataset={};el.appendChild=child=>{child.parent=el;el.children.push(child);invalid();return child};el.removeChild=child=>{detach(child);if(child.__app)child.__app.unmount();invalid()};el.remove=()=>{detach(el);if(el.__app)el.__app.unmount();invalid()};el.setAttribute=(key,value)=>{el.props[key]=value;invalid()};el.addEventListener=(event,fn)=>{el.props['on'+event[0].toUpperCase()+event.slice(1)]=fn};Object.defineProperties(el,{id:{get:()=>el.props.id,set:value=>{el.props.id=value;ids.set(value,el)}},value:{get:()=>el.props.value,set:value=>{el.props.value=value;invalid()}},textContent:{get:()=>el.text,set:value=>{el.text=String(value);el.children=[];invalid()}},innerHTML:{set:value=>{const component={template:String(value)};prepare(component);const app=createApp(component);app.mount(el)}},onclick:{set:fn=>{el.props.onClick=fn}},onchange:{set:fn=>{el.props.onChange=fn}}});return el}
  const document={createElement:domElement,querySelector:selector=>selector[0]==='#'?ids.get(selector.slice(1)):null,getElementById:id=>ids.get(id),body:domElement('div')};function domVNode(el){return originalH(el.type,el.props,el.text||el.children.map(domVNode))}const append=document.body.appendChild;document.body.appendChild=el=>{append(el);Promise.resolve().then(()=>{if(el.parent===document.body&&!el.__app){const app=createApp({render:()=>domVNode(el)});app.title=el.dataset.title||'';app.mount(el)}});return el};globalThis.document=document;
  globalThis.NativeComponents=Object.fromEntries(['Button','Input','TextArea','Checkbox','Switch','Select','Table','DataTable','Dialog','Modal','Form','Row','Column','Text'].map(name=>[name,name]));Plugins.Components=globalThis.NativeComponents;
  Plugins.ShowVue=async(component,options={})=>{const app=createApp(component,options.props||{});app.title=options.title||'';app.mount();return app.closed};
  Plugins.modal=(options={},slots={})=>{let props={...options},contents={...slots},app=null;const api={open(){if(app)app.unmount();app=createApp({setup(){return()=>originalH('Dialog',{},[contents.default?contents.default():props.component||'',contents.cancel?contents.cancel():originalH('Button',{onClick:()=>api.close()},'取消'),contents.submit?contents.submit():null])}});app.title=props.title||'';app.provide('cancel',()=>api.close()).provide('submit',()=>api.close());app.mount();return api},close(){if(app)app.unmount();if(props.afterDestroy)props.afterDestroy();return api},destroy(){return api.close()},setProps(value){props={...value};if(app&&app.open)api.open();return api},patchProps(value){Object.assign(props,value);if(app&&app.open)api.open();return api},setSlots(value){contents={...value};if(app&&app.open)api.open();return api},patchSlots(value){Object.assign(contents,value);if(app&&app.open)api.open();return api},setContent(component,props,slots){contents.default=()=>originalH(prepare(component),props,slots);if(app&&app.open)api.open();return api},setComponent(component){contents.default=()=>component;if(app&&app.open)api.open();return api}};return api};
  globalThis.__stillwindNativeVue={serialize:vnode=>{const container=node('div');renderer.render(vnode,container);const app={eventIDs:new WeakMap(),handlers:new Map()};return{id:'preview',root:serialize(container,app)}},compile:template=>Vue.compile(template,{hoistStatic:false})};
})();
`
