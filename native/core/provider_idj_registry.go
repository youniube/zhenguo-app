package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"duanjuapp/native/idj"
	"golang.org/x/net/publicsuffix"
)

const (
	idjIndexLimit   = 1 << 20
	idjPackageLimit = 1 << 20
	idjInstallLimit = 64
)

var (
	idjPackageID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(?:\.[a-z0-9][a-z0-9-]*)+$`)
	idjSourceID  = regexp.MustCompile(`^idj-[a-f0-9]{28}$`)
	idjVersion   = regexp.MustCompile(`^[0-9]{1,8}\.[0-9]{1,8}\.[0-9]{1,8}$`)
	idjFilename  = regexp.MustCompile(`^[a-zA-Z0-9_-]+\.js$`)
)

type nativeIDJInput struct {
	URL string `json:"url"`
	ID  string `json:"id"`
}

type idjEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Type        string `json:"type"`
	Adult       *bool  `json:"adult"`
	Description string `json:"description"`
	Package     string `json:"manifest"`
}

type idjManifest struct {
	idjEntry
	Schema       int      `json:"schema"`
	Entry        string   `json:"entry"`
	Capabilities []string `json:"capabilities"`
	Permissions  struct {
		HTTP    []string `json:"http"`
		Media   []string `json:"media"`
		Storage bool     `json:"storage"`
	} `json:"permissions"`
	Settings []struct {
		Key     string `json:"key"`
		Default any    `json:"default"`
	} `json:"settings"`
	Integrity struct {
		Files map[string]string `json:"files"`
	} `json:"integrity"`
}

type idjPackage struct {
	Manifest idjManifest       `json:"manifest"`
	Files    map[string]string `json:"files"`
}

type idjInstallation struct {
	Subscription string          `json:"subscription"`
	Installed    time.Time       `json:"installed"`
	Package      json.RawMessage `json:"package"`
}

type idjPlugin struct {
	idjInstallation
	source   string
	Manifest idjManifest
	script   string
	digest   string
	jar      *cookiejar.Jar
	storage  *idjStorage
	mu       sync.Mutex
	home     *idjPage
	homeAt   time.Time
	cursors  map[idjPageKey]idjCursor
}

type idjPluginInfo struct {
	idjEntry
	Source       string                   `json:"source"`
	Subscription string                   `json:"subscription,omitempty"`
	Capabilities nativeSourceCapabilities `json:"capabilities"`
}

type idjRegistry struct {
	mu        sync.RWMutex
	directory string
	transport http.RoundTripper
	plugins   map[string]*idjPlugin
	slots     chan struct{}
}

func sourceForIDJ(id string) string {
	digest := sha256.Sum256([]byte(id))
	return "idj-" + hex.EncodeToString(digest[:14])
}

func (entry idjEntry) valid() bool {
	return len(entry.ID) <= 160 && idjPackageID.MatchString(entry.ID) &&
		(entry.Type == "video" || entry.Type == "shortdrama") && entry.Adult != nil &&
		idjVersion.MatchString(entry.Version) && strings.TrimSpace(entry.Name) != "" &&
		len(entry.Name) <= 256 && len(entry.Description) <= 4096
}

func (plugin *idjPlugin) has(action string) bool {
	return slices.Contains(plugin.Manifest.Capabilities, action)
}

func (plugin *idjPlugin) info() idjPluginInfo {
	capabilities := nativeSourceCapabilities{
		ID: plugin.source, OnlineSearch: plugin.has("search"), SearchPaging: plugin.has("search"),
		CatalogPaging: plugin.has("category"), Categories: plugin.has("home") && plugin.has("category"),
		Film: plugin.Manifest.Type == "video", Fingerprint: plugin.digest,
	}
	return idjPluginInfo{idjEntry: plugin.Manifest.idjEntry, Source: plugin.source,
		Subscription: plugin.Subscription, Capabilities: capabilities}
}

func (plugin *idjPlugin) mediaDomains() []string {
	if len(plugin.Manifest.Permissions.Media) > 0 {
		return plugin.Manifest.Permissions.Media
	}
	return plugin.Manifest.Permissions.HTTP
}

func parseIDJPlugin(installation idjInstallation) (*idjPlugin, error) {
	var pkg idjPackage
	if len(installation.Package) > idjPackageLimit || json.Unmarshal(installation.Package, &pkg) != nil {
		return nil, errors.New("插件包不是有效的 idj1 JSON")
	}
	m := pkg.Manifest
	if !m.valid() || m.Schema != 1 || !idjFilename.MatchString(m.Entry) || len(pkg.Files) != 1 ||
		len(m.Capabilities) > 64 || !slices.Contains(m.Capabilities, "detail") ||
		!slices.Contains(m.Capabilities, "play") {
		return nil, errors.New("插件的 idj1 清单无效或缺少详情和播放入口")
	}
	script := pkg.Files[m.Entry]
	digest := sha256.Sum256([]byte(script))
	if script == "" || m.Integrity.Files[m.Entry] != "sha256-"+base64.StdEncoding.EncodeToString(digest[:]) {
		return nil, errors.New("插件脚本 SHA-256 校验失败")
	}
	for _, group := range [][]string{m.Permissions.HTTP, m.Permissions.Media} {
		if len(group) > 256 {
			return nil, errors.New("插件声明的域名过多")
		}
		for _, entry := range group {
			if !idjDomain(strings.TrimPrefix(entry, "*.")) {
				return nil, fmt.Errorf("插件清单含有无效域名 %q", truncate(entry, 80))
			}
		}
	}
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &idjPlugin{idjInstallation: installation, source: sourceForIDJ(m.ID), Manifest: m, script: script,
		digest: hex.EncodeToString(digest[:8]), jar: jar, cursors: map[idjPageKey]idjCursor{}}, nil
}

func loadIDJRegistry(directory string) *idjRegistry {
	registry := &idjRegistry{directory: filepath.Join(directory, "idj-plugins"),
		transport: idjPublicTransport(), plugins: map[string]*idjPlugin{}, slots: make(chan struct{}, 3)}
	entries, _ := os.ReadDir(registry.directory)
	for _, file := range entries {
		source, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !idjSourceID.MatchString(source) || len(registry.plugins) >= idjInstallLimit {
			continue
		}
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > idjPackageLimit+4096 {
			continue
		}
		body, err := os.ReadFile(registry.installPath(source))
		var installed idjInstallation
		if err != nil || json.Unmarshal(body, &installed) != nil {
			continue
		}
		if _, ok := idjHTTPS(installed.Subscription); !ok {
			continue
		}
		plugin, err := parseIDJPlugin(installed)
		if err == nil && plugin.source == source {
			registry.setStorage(plugin)
			registry.plugins[source] = plugin
		}
	}
	return registry
}

func (registry *idjRegistry) installPath(source string) string {
	return filepath.Join(registry.directory, source+".json")
}

func (registry *idjRegistry) setStorage(plugin *idjPlugin) {
	digest := sha256.Sum256([]byte(plugin.Subscription))
	name := plugin.source + "-" + hex.EncodeToString(digest[:8]) + ".storage"
	plugin.storage = &idjStorage{path: filepath.Join(registry.directory, name)}
}

func (registry *idjRegistry) plugin(source string) *idjPlugin {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	return registry.plugins[source]
}

func (registry *idjRegistry) installed() []idjPluginInfo {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	ordered := make([]*idjPlugin, 0, len(registry.plugins))
	for _, plugin := range registry.plugins {
		ordered = append(ordered, plugin)
	}
	slices.SortFunc(ordered, func(a, b *idjPlugin) int {
		if order := a.Installed.Compare(b.Installed); order != 0 {
			return order
		}
		return strings.Compare(a.source, b.source)
	})
	infos := make([]idjPluginInfo, 0, len(ordered))
	for _, plugin := range ordered {
		infos = append(infos, plugin.info())
	}
	return infos
}

func (registry *idjRegistry) index(ctx context.Context, raw string) (*url.URL, string, []idjEntry, error) {
	address, valid := idjHTTPS(strings.TrimSpace(raw))
	if !valid || len(raw) > 2048 {
		return nil, "", nil, errors.New("请输入公网 HTTPS 订阅地址")
	}
	address.Fragment = ""
	body, err := idjDownload(ctx, registry.transport, address, idjIndexLimit)
	if err != nil {
		return nil, "", nil, err
	}
	var index struct {
		Name    string     `json:"name"`
		Plugins []idjEntry `json:"plugins"`
	}
	if err := json.Unmarshal(body, &index); err != nil || index.Plugins == nil || len(index.Plugins) > 512 {
		return nil, "", nil, errors.New("地址没有返回有效的 i短剧订阅清单")
	}
	entries := []idjEntry{}
	seen := map[string]bool{}
	for _, entry := range index.Plugins {
		if !entry.valid() || seen[entry.ID] || entry.Package == "" {
			continue
		}
		packageURL, err := address.Parse(entry.Package)
		if err != nil {
			continue
		}
		if _, valid := idjHTTPS(packageURL.String()); !valid || providerMediaOrigin(packageURL) != providerMediaOrigin(address) {
			continue
		}
		packageURL.Fragment = ""
		entry.Package = packageURL.String()
		seen[entry.ID] = true
		entries = append(entries, entry)
	}
	return address, truncate(index.Name, 100), entries, nil
}

func (registry *idjRegistry) install(ctx context.Context, input nativeIDJInput) (string, error) {
	address, _, entries, err := registry.index(ctx, input.URL)
	if err != nil {
		return "", err
	}
	index := slices.IndexFunc(entries, func(entry idjEntry) bool { return entry.ID == input.ID })
	if index < 0 {
		return "", errors.New("订阅中找不到可安装的视频插件")
	}
	entry := entries[index]
	packageURL, _ := url.Parse(entry.Package)
	body, err := idjDownload(ctx, registry.transport, packageURL, idjPackageLimit)
	if err != nil {
		return "", err
	}
	plugin, err := parseIDJPlugin(idjInstallation{Subscription: address.String(), Installed: time.Now(), Package: body})
	if err != nil {
		return "", err
	}
	m := plugin.Manifest
	if m.ID != entry.ID || m.Version != entry.Version || m.Type != entry.Type || *m.Adult != *entry.Adult {
		return "", errors.New("插件包与订阅的标识、版本、类型或分级不符，请刷新订阅")
	}
	required := []string{"detail", "play"}
	for _, action := range []string{"home", "category", "search"} {
		if plugin.has(action) {
			required = append(required, action)
		}
	}
	if err := registry.invoke(ctx, plugin, "validate", required, nil); err != nil {
		return "", err
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if previous := registry.plugins[plugin.source]; previous != nil {
		if previous.Subscription != plugin.Subscription {
			return "", errors.New("同名插件已从另一订阅安装")
		}
		switch compareIDJVersion(m.Version, previous.Manifest.Version) {
		case -1:
			return "", errors.New("订阅提供的插件版本较旧")
		case 0:
			if previous.digest == plugin.digest {
				return "", nil
			}
			return "", errors.New("插件脚本已变更，请等待订阅提高版本号")
		}
		plugin.Installed, plugin.jar, plugin.storage = previous.Installed, previous.jar, previous.storage
	} else {
		if len(registry.plugins) >= idjInstallLimit {
			return "", errors.New("已达到 i短剧插件安装数量上限")
		}
		registry.setStorage(plugin)
	}
	if err := os.MkdirAll(registry.directory, 0700); err != nil {
		return "", err
	}
	data, err := json.Marshal(plugin.idjInstallation)
	if err == nil {
		err = writeNativeCacheFile(registry.installPath(plugin.source), data)
	}
	if err != nil {
		return "", err
	}
	registry.plugins[plugin.source] = plugin
	return plugin.source, nil
}

func compareIDJVersion(a, b string) int {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i, part := range left {
		x, _ := strconv.Atoi(part)
		y, _ := strconv.Atoi(right[i])
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
	}
	return 0
}

func (registry *idjRegistry) remove(id string) (string, error) {
	source := sourceForIDJ(id)
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.plugins[source] == nil {
		return "", nil
	}
	if err := os.Remove(registry.installPath(source)); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	delete(registry.plugins, source)
	return source, nil
}

func (registry *idjRegistry) invoke(ctx context.Context, plugin *idjPlugin, action string, args, result any) error {
	select {
	case registry.slots <- struct{}{}:
		defer func() { <-registry.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	host := idjHostCall{plugin: plugin, transport: registry.transport, offline: action == "validate"}
	return idj.Invoke(ctx, plugin.script, action, args, host.dispatch, result)
}
