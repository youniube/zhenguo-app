package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func hongguoDirectoryFixture() map[string]any {
	return map[string]any{"code": 0, "data": map[string]any{
		"book_info": map[string]any{"book_id": "700001", "book_name": "合成目录", "serial_count": 2},
		"item_data_list": []any{
			map[string]any{"item_id": "800001", "title": "第2000集"},
			map[string]any{"item_id": "800002", "title": "其他编号"},
		},
	}}
}

func TestHongguoDirectoryBindsCompleteOrderedEpisodes(t *testing.T) {
	entry, err := parseHongguoAppDirectory(hongguoDirectoryFixture(), "700001")
	if err != nil || len(entry.Chapters) != 2 || entry.Drama.ID != "hongguo:700001" || entry.Drama.Title != "合成目录" {
		t.Fatalf("directory did not retain the requested series: %+v %v", entry, err)
	}
	for i, id := range []string{"800001", "800002"} {
		chapter := entry.Chapters[i]
		if chapter.VideoURL != "hongguo-cenc://"+id || chapter.Source != sourceHongguo || chapter.EpisodeString(i+1) != strconv.Itoa(i+1) {
			t.Fatalf("directory changed an episode ID or sequence: %+v", chapter)
		}
	}
	for _, failure := range []string{"foreign-series", "partial", "duplicate", "web-token", "code", "base-code"} {
		t.Run(failure, func(t *testing.T) {
			value := hongguoDirectoryFixture()
			data := nestedMap(value, "data")
			info := nestedMap(data, "book_info")
			switch failure {
			case "foreign-series":
				info["book_id"] = "700002"
			case "partial":
				info["serial_count"] = 3
			case "duplicate":
				data["item_data_list"] = []any{map[string]any{"item_id": "800001"}, map[string]any{"item_id": "800001"}}
			case "web-token":
				data["item_data_list"] = []any{map[string]any{"item_id": "v1_synthetic123"}}
			case "code":
				value["code"] = 1
			case "base-code":
				value["BaseResp"] = map[string]any{"StatusCode": 1}
			}
			if _, err := parseHongguoAppDirectory(value, "700001"); err == nil {
				t.Fatal("invalid or incomplete directory was accepted")
			}
		})
	}
}

func TestHongguoDirectoryUsesV5AndReusesDetailCache(t *testing.T) {
	calls := 0
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.Path != "/reading/bookapi/directory/all_items/v" || request.URL.Query().Get("book_id") != "700001" || request.Header.Get("X-Medusa") == "" || request.Header.Get("X-SS-STUB") != "" {
			t.Error("directory did not use a bodyless V5 request bound to the series")
		}
		body, _ := json.Marshal(hongguoDirectoryFixture())
		return sourceFixtureResponse(request, http.StatusOK, string(body)), nil
	})
	d.hongguoClient().baseURL = "https://directory.example.test"
	for i := 0; i < 2; i++ {
		entry, err := d.hongguoAppDetail(context.Background(), "700001")
		if err != nil || len(entry.Chapters) != 2 {
			t.Fatalf("directory fetch failed: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("cached details issued duplicate directory requests: %d", calls)
	}
}

func TestHongguoWebDirectoryRejectsTemporaryEpisodeIDs(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		vids := []string{"800001", "800002"}
		if temporary {
			vids = []string{"v1_synthetic123", "v1_synthetic456"}
		}
		body, _ := json.Marshal(map[string]any{"loaderData": map[string]any{"detail_page": map[string]any{"seriesDetail": map[string]any{
			"series_name": "合成剧集", "vid_list": vids,
		}}}})
		d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
			return sourceFixtureResponse(request, http.StatusOK, "window._ROUTER_DATA="+string(body)+";"), nil
		})
		_, chapters, err := d.fetchHongguoWebChapters(context.Background(), "700001")
		if temporary && (err == nil || len(chapters) != 0) {
			t.Fatal("temporary web tokens were presented as numeric App episode IDs")
		}
		if !temporary && (err != nil || len(chapters) != 2) {
			t.Fatalf("valid numeric web episode IDs were rejected: %v", err)
		}
	}
}
