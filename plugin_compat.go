package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"gopkg.in/yaml.v3"
)

type pluginCompatCallbacks struct {
	Environment          func() (map[string]any, error)
	GetSystemProxy       func(context.Context) (string, error)
	SetSystemProxy       func(context.Context, bool, string, string, string, []string) error
	GetSystemProxyBypass func(context.Context) (string, error)
	SetSystemDNS         func(context.Context, string, []string) error
	Interfaces           func(context.Context) ([]string, error)
	KernelState          func() (map[string]any, error)
	ControllerPath       func() string
	KernelAction         func(context.Context, string, any) (any, error)
	AppAction            func(context.Context, string, any) (any, error)
}

var pluginCompatServices = struct {
	sync.RWMutex
	callbacks pluginCompatCallbacks
}{}

func setPluginCompatCallbacks(callbacks pluginCompatCallbacks) {
	pluginCompatServices.Lock()
	pluginCompatServices.callbacks = callbacks
	pluginCompatServices.Unlock()
}
func getPluginCompatCallbacks() pluginCompatCallbacks {
	pluginCompatServices.RLock()
	defer pluginCompatServices.RUnlock()
	return pluginCompatServices.callbacks
}

func pluginEnvironment() (map[string]any, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	data, err := stillwindDataDir()
	if err != nil {
		return nil, err
	}
	values := map[string]any{"appId": "io.github.ked33.stillwind", "appName": "Stillwind", "appVersion": "", "basePath": filepath.Dir(path), "dataDir": data, "appPath": path, "os": runtime.GOOS, "arch": runtime.GOARCH, "args": os.Args[1:], "launchArgs": os.Args[1:]}
	if callback := getPluginCompatCallbacks().Environment; callback != nil {
		extra, err := callback()
		if err != nil {
			return nil, err
		}
		for key, value := range extra {
			values[key] = value
		}
	}
	return values, nil
}

func pluginProfileID(profile savedProfile) string {
	data, _ := json.Marshal(profile)
	var fields map[string]any
	_ = json.Unmarshal(data, &fields)
	for _, name := range []string{"ID", "id"} {
		if id, ok := fields[name].(string); ok && id != "" {
			return id
		}
	}
	identity := profile.Source + "\x00" + profile.Name
	if profile.Source == "" {
		identity = profile.Path + "\x00" + profile.Name
	}
	return fmt.Sprintf("profile-%x", sha256.Sum256([]byte(identity)))
}

func profileWithID(profile savedProfile, id string) savedProfile {
	data, _ := json.Marshal(profile)
	var fields map[string]any
	_ = json.Unmarshal(data, &fields)
	fields["ID"] = id
	data, _ = json.Marshal(fields)
	_ = json.Unmarshal(data, &profile)
	return profile
}

func pluginProfileMetadata(profile savedProfile) map[string]any {
	data, _ := json.Marshal(profile)
	var native map[string]any
	_ = json.Unmarshal(data, &native)
	return map[string]any{"id": pluginProfileID(profile), "name": profile.Name, "path": profile.Path, "source": profile.Source, "_native": native}
}

func pluginProfilesSnapshot() (map[string]any, error) {
	library, err := readLibrary()
	if err != nil {
		return nil, err
	}
	profiles := make([]map[string]any, 0, len(library.Profiles))
	current := ""
	for index, profile := range library.Profiles {
		profiles = append(profiles, pluginProfileMetadata(profile))
		if index == library.Selected {
			current = pluginProfileID(profile)
		}
	}
	return map[string]any{"profiles": profiles, "currentID": current}, nil
}

func pluginProfileDetail(id string) (map[string]any, error) {
	library, err := readLibrary()
	if err != nil {
		return nil, err
	}
	for _, profile := range library.Profiles {
		if pluginProfileID(profile) != id {
			continue
		}
		data, err := readProfileBytes(profile.Path)
		if err != nil {
			return nil, err
		}
		var config map[string]any
		if yaml.Unmarshal(data, &config) != nil {
			return nil, errors.New("配置 YAML 无效")
		}
		result := pluginProfileMetadata(profile)
		result["advancedConfig"] = config
		result["generalConfig"] = map[string]any{}
		result["tunConfig"] = config["tun"]
		result["dnsConfig"] = config["dns"]
		result["sniffer"] = config["sniffer"]
		result["proxyGroupsConfig"] = config["proxy-groups"]
		result["rulesConfig"] = config["rules"]
		result["scriptConfig"] = map[string]any{"path": profile.Script}
		result["config"] = config
		return result, nil
	}
	return nil, errors.New("配置已移除，请刷新配置库")
}

func lockPluginLibrary(ctx context.Context) error {
	for !libraryMu.TryLock() {
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func pluginProfileConfiguration(record map[string]any, old *savedProfile) (map[string]any, []byte, error) {
	config := make(map[string]any)
	var original []byte
	if old != nil && old.Path != "" {
		var err error
		original, err = readProfileBytes(old.Path)
		if err != nil {
			return nil, nil, err
		}
		if yaml.Unmarshal(original, &config) != nil {
			return nil, nil, errors.New("配置 YAML 无效")
		}
	}
	if explicit, ok := record["config"].(map[string]any); ok {
		for key, value := range explicit {
			config[key] = value
		}
	}
	for _, section := range []string{"generalConfig", "advancedConfig"} {
		if fields, ok := record[section].(map[string]any); ok {
			for key, value := range fields {
				config[key] = value
			}
		}
	}
	for section, key := range map[string]string{"tunConfig": "tun", "dnsConfig": "dns", "sniffer": "sniffer", "proxyGroupsConfig": "proxy-groups", "rulesConfig": "rules"} {
		if value, exists := record[section]; exists && value != nil {
			config[key] = value
		}
	}
	if len(config) == 0 {
		config["mode"] = "rule"
	}
	return config, original, nil
}

func preparePluginProfile(record map[string]any, old *savedProfile) (savedProfile, error) {
	var profile savedProfile
	if old != nil {
		profile = *old
	} else if native, ok := record["_native"].(map[string]any); ok {
		data, _ := json.Marshal(native)
		_ = json.Unmarshal(data, &profile)
	}
	if name, ok := record["name"].(string); ok {
		profile.Name = strings.TrimSpace(name)
	}
	if profile.Name == "" {
		profile.Name = "Plugin profile"
	}
	if source, ok := record["source"].(string); ok {
		profile.Source = source
	}
	if old == nil {
		if path, ok := record["path"].(string); ok && filepath.IsAbs(path) {
			profile.Path = path
			old = &profile
		}
	}
	config, original, err := pluginProfileConfiguration(record, old)
	if err != nil {
		return profile, err
	}
	if old != nil && old.Path != "" && record["_native"] != nil {
		hasConfiguration := false
		for _, key := range []string{"config", "generalConfig", "advancedConfig", "tunConfig", "dnsConfig", "sniffer", "proxyGroupsConfig", "rulesConfig"} {
			if _, exists := record[key]; exists {
				hasConfiguration = true
			}
		}
		if !hasConfiguration {
			return profileWithID(profile, pluginProfileID(*old)), nil
		}
	}
	data, err := yaml.Marshal(config)
	if err != nil || len(data) > maxProfileBytes {
		return profile, errors.New("配置无效或超过 8 MiB")
	}
	var oldConfig map[string]any
	_ = yaml.Unmarshal(original, &oldConfig)
	before, _ := json.Marshal(oldConfig)
	after, _ := json.Marshal(config)
	if len(original) == 0 || !bytes.Equal(before, after) {
		dir, err := stillwindDataDir()
		if err != nil {
			return profile, err
		}
		dir = filepath.Join(dir, "profiles")
		if old != nil && filepath.IsAbs(old.Path) {
			dir = filepath.Dir(old.Path)
		}
		profile.Path, err = writeProfile(dir, data)
		if err != nil {
			return profile, err
		}
	}
	id, _ := record["id"].(string)
	if id == "" {
		id = fmt.Sprintf("profile-%x", sha256.Sum256([]byte(profile.Path+time.Now().String())))
	}
	profile = profileWithID(profile, id)
	return profile, nil
}

func savePluginProfiles(ctx context.Context, raw string) error {
	if len(raw) > maxProfileBytes {
		return errors.New("配置库编辑超过 8 MiB")
	}
	var request struct {
		Profiles []map[string]any `json:"profiles"`
		Known    []string         `json:"known"`
	}
	if json.Unmarshal([]byte(raw), &request) != nil || request.Profiles == nil || len(request.Profiles) > 1000 {
		return errors.New("配置库编辑无效")
	}
	snapshot, err := readLibrary()
	if err != nil {
		return err
	}
	old := make(map[string]savedProfile)
	for _, profile := range snapshot.Profiles {
		old[pluginProfileID(profile)] = profile
	}
	prepared := make(map[string]savedProfile)
	var order []string
	for _, record := range request.Profiles {
		id, _ := record["id"].(string)
		if _, duplicate := prepared[id]; duplicate && id != "" {
			return errors.New("配置 ID 重复")
		}
		var existing *savedProfile
		if profile, ok := old[id]; ok {
			existing = &profile
		}
		profile, err := preparePluginProfile(record, existing)
		if err != nil {
			return err
		}
		id = pluginProfileID(profile)
		prepared[id] = profile
		order = append(order, id)
	}
	if err := lockPluginLibrary(ctx); err != nil {
		return err
	}
	defer libraryMu.Unlock()
	fresh, err := readLibrary()
	if err != nil {
		return err
	}
	selected := ""
	if len(fresh.Profiles) > 0 {
		selected = pluginProfileID(fresh.Profiles[fresh.Selected])
	}
	current := make(map[string]savedProfile)
	for _, profile := range fresh.Profiles {
		current[pluginProfileID(profile)] = profile
	}
	known := make(map[string]bool)
	for _, id := range request.Known {
		known[id] = true
	}
	var result []savedProfile
	for _, id := range order {
		if _, wasExisting := old[id]; wasExisting {
			if _, stillExists := current[id]; !stillExists {
				continue
			}
			base, currentProfile := old[id], current[id]
			merged := currentProfile
			change := prepared[id]
			if change.Name != base.Name {
				merged.Name = change.Name
			}
			if change.Source != base.Source {
				merged.Source = change.Source
			}
			if change.Path != base.Path {
				merged.Path = change.Path
			}
			if change.Script != base.Script {
				merged.Script = change.Script
			}
			if change.SubscribeScript != base.SubscribeScript {
				merged.SubscribeScript = change.SubscribeScript
			}
			prepared[id] = merged
		}
		result = append(result, prepared[id])
		delete(current, id)
	}
	for _, profile := range fresh.Profiles {
		id := pluginProfileID(profile)
		if _, remaining := current[id]; remaining && !known[id] {
			result = append(result, profile)
		}
	}
	fresh.Profiles = result
	fresh.Selected = 0
	for index, profile := range result {
		if pluginProfileID(profile) == selected {
			fresh.Selected = index
		}
	}
	return fresh.save()
}

func pluginController() (controller, error) {
	path := ""
	if callback := getPluginCompatCallbacks().ControllerPath; callback != nil {
		path = callback()
	}
	if path == "" {
		library, err := readLibrary()
		if err != nil {
			return controller{}, err
		}
		path = library.current()
	}
	return loadController(path)
}

func pluginKernelSnapshot() (map[string]any, error) {
	if callback := getPluginCompatCallbacks().KernelState; callback != nil {
		return callback()
	}
	state := map[string]any{"config": map[string]any{}, "proxies": map[string]any{}, "running": false, "starting": false, "stopping": false, "restarting": false, "corePid": -1}
	library, err := readLibrary()
	if err != nil {
		return nil, err
	}
	if library.current() != "" {
		data, err := readProfileBytes(library.current())
		if err != nil {
			return nil, err
		}
		var config map[string]any
		if yaml.Unmarshal(data, &config) == nil {
			state["config"] = config
		}
	}
	return state, nil
}

func (host *pluginRuntime) compatREST(ctx context.Context, method, path, body string) (any, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\r\n") {
		return nil, errors.New("核心 API 路径无效")
	}
	api, err := pluginController()
	if err != nil {
		return nil, err
	}
	method = strings.ToUpper(method)
	if method != "GET" && method != "HEAD" {
		if err := api.request(ctx, method, path, body, nil); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var result any
	if err := api.request(ctx, method, path, body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (host *pluginRuntime) registerCompatTools() error {
	vm := host.vm
	native := map[string]any{
		"environment": pluginEnvironment, "profiles": pluginProfilesSnapshot, "profileDetail": pluginProfileDetail, "kernelSnapshot": pluginKernelSnapshot,
		"saveProfiles": func(raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return nil, savePluginProfiles(ctx, raw) })
		},
		"selectProfile": func(id string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				if err := lockPluginLibrary(ctx); err != nil {
					return nil, err
				}
				defer libraryMu.Unlock()
				library, err := readLibrary()
				if err != nil {
					return nil, err
				}
				for index, profile := range library.Profiles {
					if pluginProfileID(profile) == id {
						library.Selected = index
						return nil, library.save()
					}
				}
				return nil, errors.New("配置已移除")
			})
		},
		"getSystemProxy": func() goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				callback := getPluginCompatCallbacks().GetSystemProxy
				if callback == nil {
					return nil, errors.New("系统代理服务尚未接入")
				}
				return callback(ctx)
			})
		},
		"getSystemProxyBypass": func() goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				callback := getPluginCompatCallbacks().GetSystemProxyBypass
				if callback == nil {
					return nil, errors.New("系统代理服务尚未接入")
				}
				return callback(ctx)
			})
		},
		"setSystemProxy": func(enable bool, server, kind, bypass, rawServices string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				var services []string
				if json.Unmarshal([]byte(rawServices), &services) != nil {
					return nil, errors.New("代理服务列表无效")
				}
				callback := getPluginCompatCallbacks().SetSystemProxy
				if callback == nil {
					return nil, errors.New("系统代理服务尚未接入")
				}
				return nil, callback(ctx, enable, server, kind, bypass, services)
			})
		},
		"setSystemDNS": func(servers, rawServices string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				var services []string
				if json.Unmarshal([]byte(rawServices), &services) != nil {
					return nil, errors.New("DNS 服务列表无效")
				}
				callback := getPluginCompatCallbacks().SetSystemDNS
				if callback == nil {
					return nil, errors.New("系统 DNS 服务尚未接入")
				}
				return nil, callback(ctx, servers, services)
			})
		},
		"interfaces": func() goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				if callback := getPluginCompatCallbacks().Interfaces; callback != nil {
					return callback(ctx)
				}
				interfaces, err := net.Interfaces()
				if err != nil {
					return nil, err
				}
				names := make([]string, 0, len(interfaces))
				for _, item := range interfaces {
					names = append(names, item.Name)
				}
				return names, nil
			})
		},
		"rest": func(method, path, body string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return host.compatREST(ctx, method, path, body) })
		},
		"kernelAction": func(action, raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				var argument any
				if json.Unmarshal([]byte(raw), &argument) != nil {
					return nil, errors.New("核心操作参数无效")
				}
				callback := getPluginCompatCallbacks().KernelAction
				if callback == nil {
					return nil, errors.New("核心生命周期服务尚未接入")
				}
				return callback(ctx, action, argument)
			})
		},
		"appAction": func(action, raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				var argument any
				if json.Unmarshal([]byte(raw), &argument) != nil {
					return nil, errors.New("应用操作参数无效")
				}
				callback := getPluginCompatCallbacks().AppAction
				if callback == nil {
					return nil, errors.New("应用操作服务尚未接入")
				}
				return callback(ctx, action, argument)
			})
		},
		"serializeTray": func(value goja.Value) (string, error) {
			serialized, err := host.serializeMenuCallbacks(value, "direct-tray", 0)
			if err != nil {
				return "", err
			}
			if err := vm.Set("__stillwindDirectTray", serialized); err != nil {
				return "", err
			}
			encoded, err := vm.RunString("JSON.stringify(__stillwindDirectTray)")
			if err != nil {
				return "", errors.New("托盘参数无法序列化")
			}
			text := encoded.String()
			if len(text) > maxProfileBytes {
				return "", errors.New("托盘参数超过 8 MiB")
			}
			return text, nil
		},
		"plugins": func() (map[string]any, error) {
			store, err := openPluginLibrary()
			if err != nil {
				return nil, err
			}
			records := make([]map[string]any, 0, len(store.plugins))
			for _, plugin := range store.plugins {
				record := plugin.metadata()
				record["file"] = plugin.File
				records = append(records, record)
			}
			return map[string]any{"plugins": records}, nil
		},
		"pluginAction": func(action, id, raw string) goja.Value {
			if id == host.pluginFile || id == host.pluginID() {
				promise, _, reject := vm.NewPromise()
				_ = reject(vm.NewTypeError("请在当前 Hook 结束后调用自身插件管理操作"))
				return vm.ToValue(promise)
			}
			return host.asyncWork(func(ctx context.Context) (any, error) { return compatPluginAction(ctx, action, id, raw) })
		},
		"rulesets": func() (map[string]any, error) {
			rules, err := readRuleSets()
			if err != nil {
				return nil, err
			}
			data, _ := json.Marshal(rules)
			var records any
			_ = json.Unmarshal(data, &records)
			return map[string]any{"rulesets": records}, nil
		},
	}
	if err := vm.Set("__stillwindCompat", native); err != nil {
		return err
	}
	_, err := vm.RunString(pluginCompatBootstrap)
	return err
}

func compatPluginAction(ctx context.Context, action, id, raw string) (any, error) {
	store, err := openPluginLibrary()
	if err != nil {
		return nil, err
	}
	index := -1
	for at, plugin := range store.plugins {
		if plugin.File == id || plugin.CatalogID == id {
			index = at
			break
		}
	}
	if index < 0 {
		return nil, errors.New("插件已卸载")
	}
	number := strconv.Itoa(index + 1)
	if invocation, _ := ctx.Value(pluginInvocationKey{}).(*pluginInvocation); invocation != nil && invocation.plugin.File == store.plugins[index].File && (action == "disable" || action == "delete" || action == "reload") {
		return nil, errors.New("请在当前 Hook 结束后停用、卸载或重载自身")
	}
	switch action {
	case "run":
		return store.run(ctx, number)
	case "delete":
		return nil, store.changeContext(ctx, number, true)
	case "disable":
		var disabled bool
		if json.Unmarshal([]byte(raw), &disabled) != nil {
			return nil, errors.New("插件状态无效")
		}
		if store.plugins[index].Disabled == disabled {
			return nil, nil
		}
		return nil, store.changeContext(ctx, number, false)
	case "configure":
		return nil, store.configureSettings(ctx, number, raw)
	case "reload":
		return nil, store.refresh(ctx, number)
	default:
		return nil, errors.New("插件操作无效")
	}
}

const pluginCompatBootstrap = `
((native)=>{
	Plugins.GetEnv=async key=>{const env=native.environment();return key?env[key]:env};
	Plugins.GetSystemProxy=async()=>native.getSystemProxy();
	Plugins.GetSystemProxyBypass=async()=>native.getSystemProxyBypass();
	Plugins.SetSystemProxy=async(enable,server,kind='mixed',bypass='',services=[])=>native.setSystemProxy(!!enable,String(server||''),kind,bypass,JSON.stringify(services));
	Plugins.SetSystemDNS=async(servers,services=[])=>native.setSystemDNS(String(servers),JSON.stringify(services));
	Plugins.GetInterfaces=async()=>native.interfaces();
	for(const action of ['ExitApp','RestartApp','IsStartup'])Plugins[action]=async(...args)=>native.appAction(action,JSON.stringify(args));
	for(const action of ['UpdateTray','UpdateTrayMenus','UpdateTrayAndMenus'])Plugins[action]=async(...args)=>native.appAction(action,native.serializeTray(args));
	const clone=value=>value==null?value:JSON.parse(JSON.stringify(value));
	Plugins.useProfilesStore=()=>{
		let snapshot=native.profiles(),known=snapshot.profiles.map(p=>p.id),rows=[];
		const wrap=record=>{let detail;const load=()=>detail||(detail=native.profileDetail(record.id));return new Proxy(record,{get:(target,key)=>{if(key==='toJSON')return()=>({...target,...(detail||{})});if(key in target)return target[key];return load()[key]},set:(target,key,value)=>{if(key in target)target[key]=value;else load()[key]=value;return true}})};
		rows=snapshot.profiles.map(wrap);
		const store={get profiles(){return rows},set profiles(value){rows=value},get currentProfile(){return rows.find(row=>row.id===snapshot.currentID)},getProfileById:id=>rows.find(row=>row.id===id),getProfileTemplate:(name='')=>({id:Plugins.sampleID(),name,generalConfig:{},advancedConfig:{mode:'rule'},tunConfig:{},dnsConfig:{},proxyGroupsConfig:[],rulesConfig:[],scriptConfig:{code:''}}),
		setupProfiles:async()=>{snapshot=native.profiles();known=snapshot.profiles.map(p=>p.id);rows=snapshot.profiles.map(wrap)},saveProfiles:async()=>{await native.saveProfiles(JSON.stringify({profiles:rows,known}));await store.setupProfiles()},
		addProfile:async profile=>{rows.push(profile);await store.saveProfiles()},editProfile:async(id,profile)=>{const at=rows.findIndex(p=>p.id===id);if(at<0)throw Error('Profile not found');rows.splice(at,1,{...profile,id});await store.saveProfiles()},deleteProfile:async id=>{rows=rows.filter(p=>p.id!==id);await store.saveProfiles()},selectProfile:async id=>{await native.selectProfile(id);snapshot.currentID=id}};
		return store;
	};
	Plugins.useKernelApiStore=()=>{
		let state=native.kernelSnapshot();const rest=(method,path,body)=>native.rest(method,path,body===undefined?'':JSON.stringify(body));
		const store={get config(){return state.config||{}},get proxies(){return state.proxies||{}},get running(){return !!native.kernelSnapshot().running},get corePid(){return native.kernelSnapshot().corePid},get starting(){return !!native.kernelSnapshot().starting},get stopping(){return !!native.kernelSnapshot().stopping},get restarting(){return !!native.kernelSnapshot().restarting},
		refreshConfig:async()=>{state.config=await rest('GET','/configs')},updateConfig:async options=>{await rest('PATCH','/configs',options);await store.refreshConfig()},refreshProviderProxies:async()=>{const result=await rest('GET','/proxies');state.proxies=result.proxies||{}},getConfigs:()=>rest('GET','/configs'),getProxies:()=>rest('GET','/proxies'),getProviders:()=>rest('GET','/providers/proxies'),getConnections:()=>rest('GET','/connections'),deleteConnection:id=>rest('DELETE','/connections/'+encodeURIComponent(id)),deleteConnections:()=>rest('DELETE','/connections'),useProxy:(group,name)=>rest('PUT','/proxies/'+encodeURIComponent(group),{name}),getProxyEndpoint:()=>{const c=state.config||{},mixed=Number(c['mixed-port']),http=Number(c.port),socks=Number(c['socks-port']);const port=mixed||http||socks;if(!port)return undefined;let host=c['bind-address']||'127.0.0.1';if(['*','0.0.0.0','::'].includes(host))host='127.0.0.1';const auth=(c.authentication||[])[0]||'',at=auth.indexOf(':');return{host,port,schema:mixed||http?'http':'socks5',proxyType:mixed?'mixed':http?'http':'socks',username:at>=0?auth.slice(0,at):'',password:at>=0?auth.slice(at+1):''}}};
		for(const action of ['startCore','stopCore','restartCore'])store[action]=async(...args)=>native.kernelAction(action,JSON.stringify(args));return store;
	};
	Plugins.useEnvStore=()=>({env:native.environment(),get systemProxy(){return !!native.kernelSnapshot().systemProxy},get systemDNSSet(){return !!native.kernelSnapshot().systemDNSSet},updateSystemProxyStatus:async()=>!!(await Plugins.GetSystemProxy()),switchSystemProxy:async enable=>{const endpoint=Plugins.useKernelApiStore().getProxyEndpoint();if(enable&&!endpoint)throw Error('Core proxy endpoint missing');return Plugins.SetSystemProxy(enable,endpoint?endpoint.host+':'+endpoint.port:'',endpoint?endpoint.proxyType:'mixed')},setSystemProxy:async()=>Plugins.useEnvStore().switchSystemProxy(true),clearSystemProxy:async()=>Plugins.SetSystemProxy(false,'','mixed'),setSystemDNS:async servers=>Plugins.SetSystemDNS(servers)});
	Plugins.usePluginsStore=()=>({get plugins(){return native.plugins().plugins},getPluginById:id=>native.plugins().plugins.find(p=>p.id===id),manualTrigger:async(id,event,...args)=>{if(event!=='onRun')throw Error('Use plugin menus for named events');return native.pluginAction('run',id,JSON.stringify(args))},deletePlugin:async id=>native.pluginAction('delete',id,'null'),updatePlugin:async id=>native.pluginAction('reload',id,'null'),setDisabled:async(id,value)=>native.pluginAction('disable',id,JSON.stringify(value)),configure:async(id,value)=>native.pluginAction('configure',id,JSON.stringify(value))});
	Plugins.useRulesetsStore=()=>({get rulesets(){return native.rulesets().rulesets}});
	Plugins.useSubscribesStore=()=>{const profiles=Plugins.useProfilesStore();return{get subscribes(){return profiles.profiles.filter(p=>/^https?:/.test(p.source||''))},getSubscriptionById:id=>profiles.getProfileById(id)}};
	Plugins.useAppSettingsStore=()=>({app:{kernel:{get profile(){return native.profiles().currentID}}},get env(){return native.environment()}});
	Plugins.useAppStore=()=>({get appName(){return native.environment().appName},get version(){return native.environment().appVersion}});
	Plugins.isArray=Array.isArray;Plugins.isNumber=value=>typeof value==='number'&&!Number.isNaN(value);Plugins.isString=value=>typeof value==='string';Plugins.isObject=value=>value!==null&&typeof value==='object'&&!Array.isArray(value);
	Plugins.deepClone=clone;Plugins.deepAssign=(target,...sources)=>{for(const source of sources)for(const [key,value]of Object.entries(source||{})){if(value&&typeof value==='object'&&!Array.isArray(value)){target[key]=Plugins.deepAssign(target[key]&&typeof target[key]==='object'?target[key]:{},value)}else target[key]=clone(value)}return target};
	Plugins.ignoredError=async(fn,...args)=>{try{return await fn(...args)}catch(_){return undefined}};
	Plugins.asyncPool=async(items,fn,limit=4)=>{if(!Array.isArray(items)||items.length>1000||limit<1||limit>32)throw Error('Invalid async pool');const result=new Array(items.length);let next=0;await Promise.all(Array.from({length:Math.min(limit,items.length)},async()=>{for(;;){const index=next++;if(index>=items.length)return;result[index]=await fn(items[index],index)}}));return result};
	Plugins.readonly=value=>value&&typeof value==='object'?new Proxy(value,{get:(o,k)=>Plugins.readonly(o[k]),set:()=>{throw Error('Read-only value')},deleteProperty:()=>{throw Error('Read-only value')}}):value;
	const listeners=new Map();Plugins.eventBus={on:(name,fn)=>{if(!listeners.has(name))listeners.set(name,new Set());listeners.get(name).add(fn);return()=>Plugins.eventBus.off(name,fn)},off:(name,fn)=>listeners.get(name)?.delete(fn),emit:(name,...args)=>{for(const fn of listeners.get(name)||[])fn(...args)},removeAllListeners:()=>listeners.clear()};
	const env=native.environment();Plugins.APP_TITLE=env.appName;Plugins.APP_VERSION=env.appVersion;
})(__stillwindCompat);
delete globalThis.__stillwindCompat;
`
