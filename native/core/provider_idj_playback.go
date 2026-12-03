package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var idjQuality = regexp.MustCompile(`(?i)\b(240|360|480|540|576|720|900|1080|1440|2160|4320)p?\b`)

type idjStream struct {
	URL         idjText           `json:"url"`
	Format      idjText           `json:"format"`
	Name        idjText           `json:"name"`
	Label       idjText           `json:"label"`
	Quality     idjText           `json:"quality"`
	Height      idjText           `json:"height"`
	Headers     map[string]string `json:"headers"`
	Key         idjText           `json:"key"`
	HLSManifest string            `json:"hlsManifest"`
	ExpiresAt   idjText           `json:"expiresAt"`
	Proxy       struct {
		HLSKey         idjText         `json:"hlsKey"`
		SegmentDecrypt json.RawMessage `json:"segmentDecrypt"`
		DRM            struct {
			Type string  `json:"type"`
			Key  idjText `json:"key"`
		} `json:"drm"`
	} `json:"proxy"`
}

type idjPlay struct {
	Streams   []idjStream `json:"streams"`
	ExpiresAt idjText     `json:"expiresAt"`
}

func idjExpiry(value idjText) time.Time {
	if timestamp, _ := strconv.ParseInt(string(value), 10, 64); timestamp > 0 {
		if timestamp >= 100000000000 {
			return time.UnixMilli(timestamp)
		}
		return time.Unix(timestamp, 0)
	}
	result, _ := time.Parse(time.RFC3339, string(value))
	return result
}

func idjMediaKey(value string) []byte {
	for _, encoding := range []string{"hex", "base64"} {
		if key, err := idjDecode(value, encoding); err == nil && len(key) == 16 {
			return key
		}
	}
	return nil
}

func (d *Downloader) resolveIDJMedia(ctx context.Context, task Task) (providerMedia, error) {
	source, id, valid := splitProviderDramaID(task.DramaID)
	plugin := d.idj.plugin(source)
	if !valid || plugin == nil || !usableIDJItemID(id) || len(task.Chapter.VideoURL) > 32<<10 ||
		!strings.HasPrefix(task.Chapter.ID, providerDramaID(source, id)+":") {
		return providerMedia{}, errors.New("i短剧分集无效或插件尚未安装")
	}
	locator, _ := strings.CutPrefix(task.Chapter.VideoURL, "idj:")
	encoded, err := base64.RawURLEncoding.DecodeString(locator)
	var routes []idjEpisodeRoute
	if err != nil || json.Unmarshal(encoded, &routes) != nil || len(routes) == 0 || len(routes) > 8 {
		return providerMedia{}, errors.New("i短剧播放分集已失效，请重新打开详情")
	}
	var choices []providerMedia
	var lastErr error
	for _, route := range routes {
		if !usableIDJItemID(route.ID) || len(route.Line) > 1024 {
			continue
		}
		args := map[string]any{"id": id, "episodeId": route.ID, "line": route.Line}
		var result idjPlay
		if err := d.idj.invoke(ctx, plugin, "play", args, &result); err != nil {
			lastErr = err
			continue
		}
		for _, stream := range result.Streams {
			media, err := d.idjStream(ctx, plugin, route, stream, result.ExpiresAt)
			if err == nil {
				choices = append(choices, media)
			} else {
				lastErr = err
			}
			if len(choices) >= 24 {
				break
			}
		}
		if ctx.Err() != nil || len(choices) >= 24 {
			break
		}
	}
	if len(choices) == 0 {
		if lastErr == nil {
			lastErr = errors.New("插件未返回可播放的线路")
		}
		return providerMedia{}, lastErr
	}
	media := choices[0]
	media.Variants = choices[1:]
	return media, nil
}

func (d *Downloader) idjStream(ctx context.Context, plugin *idjPlugin, route idjEpisodeRoute, stream idjStream, expires idjText) (providerMedia, error) {
	address, _ := idjHTTPS(string(stream.URL))
	scope := &idjMediaAccess{transport: d.idj.transport, domains: plugin.mediaDomains(), jar: plugin.jar}
	if !scope.allow(address) {
		return providerMedia{}, errors.New("播放地址不在插件清单的媒体域名中")
	}
	format := strings.ToLower(string(stream.Format))
	if (format != "" && format != "mp4" && format != "hls" && format != "m3u8" &&
		format != "flv" && format != "webm" && format != "mkv") || providerMediaDASHURL(address.String()) {
		return providerMedia{}, errors.New("插件返回了当前未支持的播放格式")
	}
	if len(stream.Proxy.SegmentDecrypt) > 0 && string(stream.Proxy.SegmentDecrypt) != "null" {
		return providerMedia{}, errors.New("插件线路需要额外的分段处理")
	}
	headers := idjHeaders(stream.Headers)
	expiry := idjExpiry(idjText(firstNonEmpty(string(stream.ExpiresAt), string(expires))))
	credentials := &providerMediaCredentials{
		cookie: headers.Get("Cookie"), origin: providerMediaOrigin(address),
		userAgent: headers.Get("User-Agent"), referer: headers.Get("Referer"), omitReferer: headers.Get("Referer") == "",
		expires: expiry, idj: scope, extra: headers,
	}
	if !expiry.IsZero() && !time.Now().Before(expiry) {
		return providerMedia{}, errors.New("插件返回的播放地址已过期")
	}
	quality := max(stream.Height.number(), stream.Quality.number())
	if quality < 144 || quality > 4320 {
		quality = 0
		if match := idjQuality.FindStringSubmatch(firstNonEmpty(string(stream.Name), string(stream.Label), string(stream.Quality))); len(match) > 0 {
			quality = idjText(match[1]).number()
		}
	}
	name := firstNonEmpty(string(stream.Name), string(stream.Label), route.Line, "默认")
	if route.Line != "" && route.Line != name {
		name = route.Line + " · " + name
	}
	media := providerMedia{URL: address.String(), Referer: credentials.referer, RouteName: truncate(name, 120),
		Quality: quality, credentials: credentials}
	hls := format == "hls" || format == "m3u8" || providerMediaHLSURL(media.URL)
	if stream.Proxy.DRM.Type != "" && stream.Proxy.DRM.Type != "cenc-ctr" {
		return providerMedia{}, errors.New("插件返回了当前未支持的媒体保护格式")
	}
	if hls {
		media.HLSKey = idjMediaKey(firstNonEmpty(string(stream.Proxy.HLSKey), string(stream.Key)))
		switch {
		case stream.HLSManifest != "":
			if !nativePlaylistPrefix([]byte(stream.HLSManifest)) {
				return providerMedia{}, errors.New("插件返回的 HLS 清单无效")
			}
			media.Playlist = stream.HLSManifest
		case !providerMediaHLSURL(media.URL):
			playlist, final, err := d.fetchMediaPlaylist(providerMediaContext(ctx, credentials), media.URL, media.Referer)
			if err != nil {
				return providerMedia{}, err
			}
			media.Playlist, media.URL = playlist, final
		}
	} else if raw := firstNonEmpty(string(stream.Proxy.DRM.Key), string(stream.Key)); raw != "" {
		media.CENCKey = idjMediaKey(raw)
		if len(media.CENCKey) != 16 {
			return providerMedia{}, errors.New("插件返回的播放密钥无效")
		}
	}
	return media, nil
}

func (credentials *providerMediaCredentials) applyIDJ(request *http.Request) error {
	if !credentials.idj.allow(request.URL) {
		return errors.New("媒体地址超出插件清单的授权域名")
	}
	if !validProviderMediaCredentials(credentials, 0) {
		return errors.New("插件播放地址已过期，请重新解析")
	}
	if providerMediaOrigin(request.URL) == credentials.origin {
		for key, values := range credentials.extra {
			if key != "Range" {
				request.Header[key] = append([]string(nil), values...)
			}
		}
	}
	return nil
}
