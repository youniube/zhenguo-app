package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (d *Downloader) fetchHongguoAppDirectory(ctx context.Context, seriesID string) (hongguoDetailEntry, error) {
	device, err := d.hongguoPlaybackSession(ctx, "")
	if err != nil {
		return hongguoDetailEntry{}, err
	}
	client := d.hongguoClient()
	client.mu.Lock()
	base := client.baseURL
	client.mu.Unlock()
	hosts := []string{"https://api5-normal-sinfonlinea.fqnovel.com", hongguoAppBaseURL, "https://api5-normal-sinfonlinec.fqnovel.com"}
	if base != hongguoAppBaseURL {
		hosts = []string{base}
	}
	var lastErr error
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return hongguoDetailEntry{}, err
		}
		query := hongguoPlaybackV5Query(device)
		query.Set("book_id", seriesID)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(host, "/")+"/reading/bookapi/directory/all_items/v?"+query.Encode(), nil)
		if err != nil {
			return hongguoDetailEntry{}, err
		}
		request.Header.Set("User-Agent", "com.phoenix.read/73932")
		request.Header.Set("Accept", "application/json")
		if err := d.signHongguoPlaybackV5(request, nil); err != nil {
			return hongguoDetailEntry{}, err
		}
		response, err := d.doCatalogRequestWithTimeout(request, 10*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, providerMaxBodyBytes+1))
		response.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if response.StatusCode != http.StatusOK || len(body) > providerMaxBodyBytes {
			lastErr = fmt.Errorf("红果分集目录 HTTP %d 或响应过大", response.StatusCode)
			continue
		}
		var result map[string]any
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		if decoder.Decode(&result) != nil {
			lastErr = errors.New("红果分集目录未返回有效数据")
			continue
		}
		entry, err := parseHongguoAppDirectory(result, seriesID)
		if err == nil {
			return entry, nil
		}
		lastErr = err
	}
	return hongguoDetailEntry{}, lastErr
}

func parseHongguoAppDirectory(result map[string]any, seriesID string) (hongguoDetailEntry, error) {
	data := nestedMap(result, "data")
	info := nestedMap(data, "book_info")
	for _, code := range []string{mapString(result, "code", "Code"), mapString(nestedMap(result, "BaseResp"), "StatusCode")} {
		if code != "" && code != "0" {
			return hongguoDetailEntry{}, errors.New("红果分集目录暂不可用")
		}
	}
	if returnedID := mapString(info, "book_id"); returnedID != "" && returnedID != seriesID {
		return hongguoDetailEntry{}, errors.New("红果目录返回了其他剧集")
	}
	entry := hongguoDetailEntry{Drama: Drama{
		ID: providerDramaID(sourceHongguo, seriesID), Source: sourceHongguo, SourceID: seriesID,
		Title: firstNonEmpty(mapString(info, "book_name", "original_book_name"), seriesID),
		Desc:  mapString(info, "abstract"), Cover: mapString(info, "thumb_url"), CoverURL: mapString(info, "thumb_url"),
		TotalEpisode: mapString(info, "serial_count"), EpisodeCount: mapString(info, "serial_count"),
	}}
	seen := map[string]bool{}
	for i, raw := range anyList(data["item_data_list"]) {
		row, _ := raw.(map[string]any)
		id := mapString(row, "item_id", "vid")
		if !hongguoNumericID.MatchString(id) || seen[id] {
			return hongguoDetailEntry{}, errors.New("红果目录分集标识无效或重复")
		}
		seen[id] = true
		entry.Chapters = append(entry.Chapters, Chapter{
			ID: providerChapterID(sourceHongguo, seriesID, id), Source: sourceHongguo,
			Title: fmt.Sprintf("第%d集", i+1), VideoURL: "hongguo-cenc://" + id, CurrentEpisode: rawEpisode(i + 1),
		})
	}
	total, _ := strconv.Atoi(mapString(info, "serial_count"))
	if len(entry.Chapters) == 0 || total > len(entry.Chapters) {
		return hongguoDetailEntry{}, errors.New("红果目录未返回完整分集")
	}
	return entry, nil
}
