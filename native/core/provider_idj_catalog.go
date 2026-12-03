package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type idjText string

func (text *idjText) UnmarshalJSON(data []byte) error {
	var value string
	if len(data) > 0 {
		if data[0] == '"' {
			_ = json.Unmarshal(data, &value)
		} else if data[0] == '-' || data[0] >= '0' && data[0] <= '9' {
			value = string(data)
		}
	}
	*text = idjText(strings.TrimSpace(value))
	return nil
}

func (text idjText) number() int {
	value, _ := strconv.Atoi(string(text))
	return value
}

type idjItem struct {
	ID           idjText   `json:"id"`
	Title        idjText   `json:"title"`
	Cover        idjText   `json:"cover"`
	Desc         idjText   `json:"desc"`
	Remarks      idjText   `json:"remarks"`
	EpisodeCount idjText   `json:"episodeCount"`
	Tags         []idjText `json:"tags"`
}

type idjPage struct {
	Items      []idjItem `json:"items"`
	Categories []struct {
		ID   idjText `json:"id"`
		Name idjText `json:"name"`
	} `json:"categories"`
	HasMore    bool    `json:"hasMore"`
	NextCursor idjText `json:"nextCursor"`
	NextOffset idjText `json:"nextOffset"`
	SessionID  idjText `json:"sessionId"`
}

type idjCursor struct {
	cursor  string
	offset  int
	session string
}

type idjPageKey struct {
	filter string
	search bool
	page   int
}

func encodeIDJCategory(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func decodeIDJCategory(value string) (string, bool) {
	if len(value) > 684 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return string(raw), err == nil && len(raw) <= 512
}

func usableIDJItemID(id string) bool {
	return id != "" && len(id) <= 2048 && !strings.ContainsAny(id, "\x00\r\n")
}

func (plugin *idjPlugin) drama(item idjItem, category string) nativeDrama {
	id := string(item.ID)
	if !usableIDJItemID(id) || item.Title == "" {
		return nativeDrama{}
	}
	cover := string(item.Cover)
	address, _ := idjHTTPS(cover)
	if !idjAllowed(address, plugin.mediaDomains()) {
		cover = ""
	}
	tags := make([]string, 0, min(20, len(item.Tags)))
	for _, tag := range item.Tags[:cap(tags)] {
		tags = append(tags, truncate(string(tag), 48))
	}
	if plugin.Manifest.Type == "shortdrama" && category == "" {
		category = "短剧"
	}
	return nativeDrama{
		MetadataSchema: 1, ID: providerDramaID(plugin.source, id), Source: plugin.source, SourceID: id,
		Title: truncate(string(item.Title), 256), Description: truncate(firstNonEmpty(string(item.Desc), string(item.Remarks)), 6000),
		Cover: cover, Category: category, Episodes: max(0, item.EpisodeCount.number()), Tags: tags,
	}
}

func (plugin *idjPlugin) dramas(items []idjItem, category string) []nativeDrama {
	result := make([]nativeDrama, 0, min(300, len(items)))
	seen := map[string]bool{}
	for _, item := range items {
		if len(result) >= 300 {
			break
		}
		if drama := plugin.drama(item, category); drama.ID != "" && !seen[drama.ID] {
			seen[drama.ID] = true
			result = append(result, drama)
		}
	}
	return result
}

func (registry *idjRegistry) homePage(ctx context.Context, plugin *idjPlugin) (*idjPage, error) {
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	if plugin.home != nil && time.Since(plugin.homeAt) < 10*time.Minute {
		return plugin.home, nil
	}
	var home idjPage
	if err := registry.invoke(ctx, plugin, "home", map[string]any{}, &home); err != nil {
		return nil, err
	}
	plugin.home, plugin.homeAt = &home, time.Now()
	return &home, nil
}

func (engine *nativeEngine) idjCategories(ctx context.Context, source string) ([]nativeCategory, error) {
	registry := engine.downloader.idj
	plugin := registry.plugin(source)
	if plugin == nil {
		return nil, errors.New("请先安装此 i短剧插件")
	}
	categories := []nativeCategory{{Name: "全部"}}
	if !plugin.has("home") || !plugin.has("category") {
		return categories, nil
	}
	home, err := registry.homePage(ctx, plugin)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, category := range home.Categories {
		id := string(category.ID)
		if id != "" && len(id) <= 512 && !seen[id] && category.Name != "" {
			seen[id] = true
			categories = append(categories, nativeCategory{ID: encodeIDJCategory(id), Name: truncate(string(category.Name), 80)})
		}
	}
	return categories, nil
}

func (engine *nativeEngine) idjCatalog(ctx context.Context, input nativeInput) (nativeCatalogResult, error) {
	registry := engine.downloader.idj
	result := nativeCatalogResult{Page: max(1, input.Page), Items: []nativeDrama{}}
	if result.Page > 1000 {
		return result, errors.New("插件目录页码超出范围")
	}
	key := nativeCatalogKey(input.Source, input.Category)
	unlock, err := engine.lockSourceCatalog(ctx, input.Source)
	if err != nil {
		return result, err
	}
	defer unlock()
	plugin := registry.plugin(input.Source)
	if plugin == nil {
		return result, errors.New("请先安装此 i短剧插件")
	}
	category, valid := decodeIDJCategory(input.Category)
	if !valid {
		return result, errors.New("无效的 i短剧分类")
	}

	query := strings.TrimSpace(input.Query)
	search := query != ""
	var data idjPage
	var name string
	action := "category"
	params := map[string]any{"page": result.Page}
	if search {
		if !plugin.has("search") {
			return result, errors.New("此插件不支持在线搜索")
		}
		action, params["keyword"] = "search", query
	} else {
		if !input.Force && result.Page == 1 {
			if cached := engine.nativeCached(key); cached.Fresh && cached.Page == 1 {
				return cached, nil
			}
		}
		if plugin.has("home") {
			home, err := registry.homePage(ctx, plugin)
			if err != nil {
				return result, err
			}
			for _, entry := range home.Categories {
				if (category == "" || category == string(entry.ID)) && entry.ID != "" && entry.Name != "" {
					category, name = string(entry.ID), string(entry.Name)
					break
				}
			}
			if !plugin.has("category") || category == "" {
				data.Items = home.Items
				action = ""
			}
		} else if !plugin.has("category") {
			action = ""
		}
		params["id"] = category
	}
	if action != "" {
		pageKey := idjPageKey{filter: category, page: result.Page}
		if search {
			pageKey.filter, pageKey.search = query, true
		}
		plugin.mu.Lock()
		cursor, found := plugin.cursors[pageKey]
		plugin.mu.Unlock()
		if found && result.Page > 1 {
			if cursor.cursor != "" {
				params["cursor"] = cursor.cursor
			}
			if cursor.offset >= 0 {
				params["offset"] = cursor.offset
			}
			if cursor.session != "" {
				params["sessionId"] = cursor.session
			}
		}
		if err := registry.invoke(ctx, plugin, action, params, &data); err != nil {
			return result, err
		}
		if result.Page == 1 {
			plugin.mu.Lock()
			for k := range plugin.cursors {
				if k.search == pageKey.search && k.filter == pageKey.filter {
					delete(plugin.cursors, k)
				}
			}
			plugin.mu.Unlock()
		}
		if data.HasMore && (data.NextCursor != "" || data.NextOffset != "" || data.SessionID != "") {
			pageKey.page++
			offset, err := strconv.Atoi(string(data.NextOffset))
			if err != nil {
				offset = -1
			}
			plugin.mu.Lock()
			if len(plugin.cursors) >= 256 {
				clear(plugin.cursors)
			}
			plugin.cursors[pageKey] = idjCursor{cursor: truncate(string(data.NextCursor), 4096), offset: offset, session: truncate(string(data.SessionID), 2048)}
			plugin.mu.Unlock()
		}
	}
	result.Items = plugin.dramas(data.Items, name)
	result.HasMore = data.HasMore && len(result.Items) > 0
	if !search {
		engine.saveCatalogCache(key, &result)
	}
	return result, nil
}

type idjEpisode struct {
	ID     idjText `json:"id"`
	Name   idjText `json:"name"`
	Number idjText `json:"number"`
	VIP    bool    `json:"vip"`
}

type idjDetail struct {
	idjItem
	Mode  string    `json:"mode"`
	Items []idjItem `json:"items"`
	Lines []struct {
		Name     idjText      `json:"name"`
		Episodes []idjEpisode `json:"episodes"`
	} `json:"lines"`
}

type idjEpisodeRoute struct {
	ID   string `json:"id"`
	Line string `json:"line"`
}

func (detail idjDetail) chapters(source, sourceID string) []Chapter {
	type episode struct {
		name   string
		number int
		vip    bool
		routes []idjEpisodeRoute
	}
	groups := map[string]*episode{}
	var order []string
	single := true
	for _, line := range detail.Lines {
		single = single && len(line.Episodes) <= 1
	}
	for _, line := range detail.Lines {
		for _, row := range line.Episodes {
			id, name := string(row.ID), truncate(string(row.Name), 256)
			if !usableIDJItemID(id) {
				continue
			}
			number := row.Number.number()
			if number <= 0 {
				number = aiEpisodeNumber(name)
			}
			key := "id:" + id
			if number > 0 {
				key = "ep:" + strconv.Itoa(number)
			} else if single {
				key = "single"
			}
			item := groups[key]
			if item == nil {
				if len(order) >= 1000 {
					continue
				}
				item = &episode{name: name, number: number, vip: row.VIP}
				groups[key] = item
				order = append(order, key)
			}
			if len(item.routes) < 8 {
				item.routes = append(item.routes, idjEpisodeRoute{ID: id, Line: truncate(string(line.Name), 256)})
			}
		}
	}
	chapters := make([]Chapter, 0, len(order))
	used := map[int]bool{}
	for _, item := range groups {
		used[item.number] = item.number > 0
	}
	nextNumber := 1
	for _, key := range order {
		item := groups[key]
		number := item.number
		if number <= 0 {
			for used[nextNumber] {
				nextNumber++
			}
			number = nextNumber
			nextNumber++
		}
		title := firstNonEmpty(item.name, fmt.Sprintf("第%d集", number))
		locator, _ := json.Marshal(item.routes)
		digest := sha256.Sum256([]byte(key))
		chapters = append(chapters, Chapter{
			ID:     providerChapterID(source, sourceID, hex.EncodeToString(digest[:8])),
			Source: source, Title: title, VIP: item.vip, CurrentEpisode: json.RawMessage(strconv.Itoa(number)),
			VideoURL: "idj:" + base64.RawURLEncoding.EncodeToString(locator),
		})
	}
	return chapters
}

func (engine *nativeEngine) idjDetail(ctx context.Context, drama nativeDrama, source, sourceID string) (any, error) {
	registry := engine.downloader.idj
	plugin := registry.plugin(source)
	if plugin == nil || !usableIDJItemID(sourceID) {
		return nil, errors.New("i短剧剧集标识无效或插件尚未安装")
	}
	var detail idjDetail
	if err := registry.invoke(ctx, plugin, "detail", map[string]any{"id": sourceID}, &detail); err != nil {
		return nil, err
	}
	detail.ID = idjText(sourceID)
	detail.Title = idjText(firstNonEmpty(string(detail.Title), drama.Title))
	fresh := mergeNativeDrama(drama, plugin.drama(detail.idjItem, drama.Category))
	fresh.Source, fresh.SourceID = source, sourceID
	children := []nativeDrama{}
	chapters := detail.chapters(source, sourceID)
	if detail.Mode == "list" {
		for _, item := range plugin.dramas(detail.Items, drama.Category) {
			if item.ID != drama.ID {
				children = append(children, item)
			}
		}
	}
	if len(chapters) == 0 && len(children) == 0 {
		return nil, errors.New("该条目暂时没有可播放的分集")
	}
	fresh.Episodes = len(chapters)
	warning := ""
	if err := engine.saveDetailMetadata(fresh); err != nil {
		warning = err.Error()
	}
	return map[string]any{"drama": fresh, "chapters": chapters, "related": children, "warning": warning}, nil
}
