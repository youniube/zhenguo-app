package core

import (
	"context"
	"errors"
	"strings"
	"time"
)

func (engine *nativeEngine) manageIDJ(ctx context.Context, command string, input nativeIDJInput) (any, error) {
	registry := engine.downloader.idj
	if registry == nil {
		return nil, errNativeBuildSource
	}
	switch command {
	case "inspect":
		_, name, entries, err := registry.index(ctx, input.URL)
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": name, "entries": entries}, nil
	case "install", "remove":
		if len(input.ID) > 160 || !idjPackageID.MatchString(input.ID) {
			return nil, errors.New("i短剧插件标识无效")
		}
		unlock, err := engine.lockSourceCatalog(ctx, sourceForIDJ(input.ID))
		if err != nil {
			return nil, err
		}
		defer unlock()
		var changed string
		if command == "install" {
			changed, err = registry.install(ctx, input)
		} else {
			changed, err = registry.remove(input.ID)
		}
		if err != nil {
			return nil, err
		}
		if changed != "" {
			engine.clearIDJCatalog(changed)
		}
		return map[string]any{"installed": registry.installed()}, nil
	}
	return nil, errors.New("未知的 i短剧插件操作")
}

func (engine *nativeEngine) resetIDJCatalogFreshness() {
	for key, state := range engine.catalogStates {
		source, _, _ := strings.Cut(key, "|")
		if idjSourceID.MatchString(source) {
			state.UpdatedAt = time.Time{}
			engine.catalogStates[key] = state
		}
	}
}

func (engine *nativeEngine) clearIDJCatalog(source string) {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	for key := range engine.catalogs {
		if key == source || strings.HasPrefix(key, source+"|") {
			delete(engine.catalogs, key)
		}
	}
	for key := range engine.catalogStates {
		if key == source || strings.HasPrefix(key, source+"|") {
			delete(engine.catalogStates, key)
		}
	}
	delete(engine.categoryOptions, source)
	_ = engine.writeCatalogDiskLocked()
}
