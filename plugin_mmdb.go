package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/oschwald/geoip2-golang"
)

const maxPluginMMDBBytes = 128 << 20
const maxPluginMMDBCacheBytes = 256 << 20

type pluginMMDBCacheEntry struct {
	reader     *geoip2.Reader
	references int
	bytes      int64
}

var pluginMMDBCache = struct {
	sync.RWMutex
	entries map[string]*pluginMMDBCacheEntry
	bytes   int64
}{entries: make(map[string]*pluginMMDBCacheEntry)}

// Each runtime owns its IDs. A query may use any path that this runtime has
// opened, but another plugin's reference never grants access to that reader.
type pluginMMDBStore struct {
	mu         sync.RWMutex
	base       string
	references map[string]map[string]bool
	closed     bool
}

func newPluginMMDBStore(base string) *pluginMMDBStore {
	return &pluginMMDBStore{base: base, references: make(map[string]map[string]bool)}
}

func (store *pluginMMDBStore) path(raw string) (string, error) {
	path, err := pluginFilePath(store.base, raw)
	if err != nil {
		return "", err
	}
	path = filepath.Clean(path)
	return path, nil
}

func (store *pluginMMDBStore) open(path, id string) error {
	if strings.TrimSpace(id) == "" || len(id) > 128 {
		return errors.New("MMDB 引用 ID 无效")
	}
	path, err := store.path(path)
	if err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed {
		return errors.New("插件 MMDB 资源已关闭")
	}
	if store.references[path][id] {
		return nil
	}
	if len(store.references) >= 8 && store.references[path] == nil {
		return errors.New("每个插件最多打开 8 个 MMDB 文件")
	}
	var count int
	for _, refs := range store.references {
		count += len(refs)
	}
	if count >= 64 {
		return errors.New("每个插件最多保留 64 个 MMDB 引用")
	}
	pluginMMDBCache.Lock()
	defer pluginMMDBCache.Unlock()
	entry := pluginMMDBCache.entries[path]
	if entry == nil {
		file, err := os.Open(path)
		if err != nil {
			return errors.New("无法读取 MMDB 文件")
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return errors.New("无法读取 MMDB 文件")
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxPluginMMDBBytes {
			return errors.New("MMDB 文件无效或超过 128 MiB")
		}
		if len(pluginMMDBCache.entries) >= 64 || pluginMMDBCache.bytes+info.Size() > maxPluginMMDBCacheBytes {
			return errors.New("MMDB 缓存超过 64 个文件或 256 MiB")
		}
		// Read an immutable bounded snapshot, so a concurrent file replacement
		// cannot bypass the size limit or mutate a shared cached database.
		data, err := io.ReadAll(io.LimitReader(file, maxPluginMMDBBytes+1))
		if err != nil || len(data) > maxPluginMMDBBytes {
			return errors.New("MMDB 文件无效或超过 128 MiB")
		}
		if pluginMMDBCache.bytes+int64(len(data)) > maxPluginMMDBCacheBytes {
			return errors.New("MMDB 缓存超过 256 MiB")
		}
		reader, err := geoip2.FromBytes(data)
		if err != nil {
			if reader != nil {
				_ = reader.Close()
			}
			return errors.New("无法解析 MMDB 文件")
		}
		entry = &pluginMMDBCacheEntry{reader: reader, bytes: int64(len(data))}
		pluginMMDBCache.entries[path] = entry
		pluginMMDBCache.bytes += entry.bytes
	}
	entry.references++
	if store.references[path] == nil {
		store.references[path] = make(map[string]bool)
	}
	store.references[path][id] = true
	return nil
}

func (store *pluginMMDBStore) close(path, id string) error {
	path, err := store.path(path)
	if err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if !store.references[path][id] {
		return errors.New("此插件未打开对应的 MMDB 引用")
	}
	pluginMMDBCache.Lock()
	defer pluginMMDBCache.Unlock()
	delete(store.references[path], id)
	if len(store.references[path]) == 0 {
		delete(store.references, path)
	}
	return releasePluginMMDBLocked(path, 1)
}

// The caller owns the cache write lock, so a close cannot race a lookup.
func releasePluginMMDBLocked(path string, count int) error {
	entry := pluginMMDBCache.entries[path]
	if entry == nil {
		return nil
	}
	entry.references -= count
	if entry.references > 0 {
		return nil
	}
	delete(pluginMMDBCache.entries, path)
	pluginMMDBCache.bytes -= entry.bytes
	return entry.reader.Close()
}

func (store *pluginMMDBStore) closeAll() error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed {
		return nil
	}
	store.closed = true
	pluginMMDBCache.Lock()
	defer pluginMMDBCache.Unlock()
	var failures []error
	for path, refs := range store.references {
		if err := releasePluginMMDBLocked(path, len(refs)); err != nil {
			failures = append(failures, err)
		}
	}
	store.references = nil
	return errors.Join(failures...)
}

func (store *pluginMMDBStore) query(path, ip, kind string) (string, error) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return "", errors.New("MMDB 查询需要有效的 IP 地址")
	}
	if kind == "" {
		kind = "Country"
	}
	switch kind {
	case "ASN", "AnonymousIP", "City", "ConnectionType", "Country", "Domain", "Enterprise":
	default:
		return "", errors.New("MMDB 查询类型无效")
	}
	path, err := store.path(path)
	if err != nil {
		return "", err
	}
	store.mu.RLock()
	defer store.mu.RUnlock()
	if store.closed || len(store.references[path]) == 0 {
		return "", errors.New("此插件未打开对应的 MMDB 文件")
	}
	pluginMMDBCache.RLock()
	defer pluginMMDBCache.RUnlock()
	entry := pluginMMDBCache.entries[path]
	if entry == nil {
		return "", errors.New("MMDB 文件已关闭")
	}
	var record any
	switch kind {
	case "ASN":
		record, err = entry.reader.ASN(parsed)
	case "AnonymousIP":
		record, err = entry.reader.AnonymousIP(parsed)
	case "City":
		record, err = entry.reader.City(parsed)
	case "ConnectionType":
		record, err = entry.reader.ConnectionType(parsed)
	case "Country":
		record, err = entry.reader.Country(parsed)
	case "Domain":
		record, err = entry.reader.Domain(parsed)
	case "Enterprise":
		record, err = entry.reader.Enterprise(parsed)
	}
	if err != nil {
		return "", fmt.Errorf("MMDB 查询失败（%s）", kind)
	}
	data, err := json.Marshal(record)
	if err != nil || len(data) > 1<<20 {
		return "", errors.New("MMDB 查询结果无效或超过 1 MiB")
	}
	return string(data), nil
}

// Parent integration: retain the returned store on the runtime and call
// closeAll after cancelling that runtime's resources. No VM access is needed
// for cleanup, and all native operations synchronize their reader references.
func registerPluginMMDB(host *pluginRuntime) (*pluginMMDBStore, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return nil, err
	}
	store := newPluginMMDBStore(base)
	if err := host.vm.Set("__stillwindMMDB", map[string]any{"open": store.open, "close": store.close, "query": store.query}); err != nil {
		return nil, err
	}
	_, err = host.vm.RunString(`
		((native) => {
			Plugins.OpenMMDB = async (path, id) => {
				native.open(path, id);
				return {close: async () => Plugins.CloseMMDB(path, id), query: async (ip, type = "Country") => JSON.parse(native.query(path, ip, type))};
			};
			Plugins.CloseMMDB = async (path, id) => { native.close(path, id); return "Success"; };
			Plugins.QueryMMDB = async (path, ip, type = "Country") => JSON.parse(native.query(path, ip, type));
		})(__stillwindMMDB);
		delete globalThis.__stillwindMMDB;
	`)
	if err != nil {
		_ = store.closeAll()
		return nil, err
	}
	return store, nil
}
