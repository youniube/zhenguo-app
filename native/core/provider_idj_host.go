package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

type idjHostCall struct {
	plugin    *idjPlugin
	transport http.RoundTripper
	nodes     []*html.Node
	requests  int
	htmlBytes int
	offline   bool
}

func (call *idjHostCall) dispatch(ctx context.Context, operation string, raw json.RawMessage) (any, error) {
	var args []json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || len(args) == 0 {
		return nil, errors.New("E_PARSE|插件宿主参数无效")
	}
	switch {
	case operation == "http.request" && !call.offline:
		return call.request(ctx, args[0])
	case operation == "http.allowed":
		address, _ := idjHTTPS(idjStringArg(args, 0))
		return idjAllowed(address, call.plugin.Manifest.Permissions.HTTP), nil
	case operation == "url.resolve":
		return idjResolveURL(idjStringArg(args, 0), idjStringArg(args, 1)), nil
	case strings.HasPrefix(operation, "html."):
		return call.html(operation, args)
	case strings.HasPrefix(operation, "crypto.") || operation == "codec.convert":
		return idjCrypto(operation, args)
	case strings.HasPrefix(operation, "storage.") && !call.offline && call.plugin.Manifest.Permissions.Storage:
		return call.plugin.storage.operation(operation, args)
	case operation == "settings.get":
		for _, setting := range call.plugin.Manifest.Settings {
			if setting.Key == idjStringArg(args, 0) {
				return setting.Default, nil
			}
		}
		return nil, nil
	default:
		return nil, errors.New("E_PERMISSION|插件宿主能力不可用")
	}
}

func idjStringArg(args []json.RawMessage, index int) string {
	var text string
	if index < len(args) {
		_ = json.Unmarshal(args[index], &text)
	}
	return text
}

func idjResolveURL(base, address string) string {
	if len(address) > 16384 || len(base) > 16384 {
		return ""
	}
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	if base != "" {
		root, err := url.Parse(base)
		if err != nil {
			return ""
		}
		u = root.ResolveReference(u)
	}
	return u.String()
}

func (call *idjHostCall) registerNode(n *html.Node) int {
	call.nodes = append(call.nodes, n)
	return len(call.nodes)
}

func (call *idjHostCall) html(operation string, args []json.RawMessage) (any, error) {
	if operation == "html.parse" {
		body := idjStringArg(args, 0)
		if len(call.nodes) > 20000 || call.htmlBytes+len(body) > 8<<20 {
			return nil, errors.New("E_PARSE|插件 HTML 节点过多")
		}
		call.htmlBytes += len(body)
		n, err := html.Parse(strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		return call.registerNode(n), nil
	}
	var id int
	if json.Unmarshal(args[0], &id) != nil || id <= 0 || id > len(call.nodes) {
		return nil, errors.New("E_PARSE|插件 HTML 节点无效")
	}
	n := call.nodes[id-1]
	switch operation {
	case "html.select":
		css := idjStringArg(args, 1)
		if len(css) > 1024 {
			return nil, errors.New("E_PARSE|插件 CSS 选择器过长")
		}
		selector, err := cascadia.Compile(css)
		if err != nil {
			return nil, errors.New("E_PARSE|插件 CSS 选择器无效")
		}
		var first bool
		if len(args) > 2 {
			_ = json.Unmarshal(args[2], &first)
		}
		result := []int{}
		if first {
			if node := cascadia.Query(n, selector); node != nil {
				result = append(result, call.registerNode(node))
			}
			return result, nil
		}
		for _, node := range cascadia.QueryAll(n, selector) {
			if len(result) >= 3000 || len(call.nodes) >= 20000 {
				break
			}
			result = append(result, call.registerNode(node))
		}
		return result, nil
	case "html.value":
		switch idjStringArg(args, 1) {
		case "text":
			var value strings.Builder
			for child := range n.Descendants() {
				if child.Type == html.TextNode {
					value.WriteString(child.Data)
				}
			}
			return value.String(), nil
		case "attr":
			name := idjStringArg(args, 2)
			for _, attr := range n.Attr {
				if attr.Key == name {
					return attr.Val, nil
				}
			}
			return "", nil
		case "tag":
			return n.Data, nil
		case "html", "outerHtml":
			var value bytes.Buffer
			if idjStringArg(args, 1) == "outerHtml" {
				_ = html.Render(&value, n)
			} else {
				for child := n.FirstChild; child != nil; child = child.NextSibling {
					_ = html.Render(&value, child)
				}
			}
			return value.String(), nil
		}
	}
	return nil, errors.New("E_UNSUPPORTED|插件 HTML 操作无效")
}

type idjStorage struct {
	mu   sync.Mutex
	path string
	data map[string]json.RawMessage
}

func (storage *idjStorage) operation(operation string, args []json.RawMessage) (any, error) {
	const limit = 1 << 20
	key := idjStringArg(args, 0)
	if key == "" || len(key) > 512 {
		return nil, errors.New("E_PARSE|插件存储键无效")
	}
	storage.mu.Lock()
	defer storage.mu.Unlock()
	if storage.data == nil {
		if info, err := os.Stat(storage.path); err == nil && info.Mode().IsRegular() && info.Size() <= limit {
			if data, err := os.ReadFile(storage.path); err == nil {
				_ = json.Unmarshal(data, &storage.data)
			}
		}
		if storage.data == nil {
			storage.data = map[string]json.RawMessage{}
		}
	}
	previous, exists := storage.data[key]
	switch operation {
	case "storage.get":
		return previous, nil
	case "storage.set":
		if len(args) != 2 {
			return nil, errors.New("E_PARSE|插件存储值无效")
		}
		storage.data[key] = args[1]
	case "storage.remove":
		if !exists {
			return true, nil
		}
		delete(storage.data, key)
	default:
		return nil, errors.New("E_UNSUPPORTED|插件存储操作无效")
	}
	data, err := json.Marshal(storage.data)
	if len(data) > limit {
		err = errors.New("插件存储超过 1 MB")
	}
	if err == nil {
		err = writeNativeCacheFile(storage.path, data)
	}
	if err != nil {
		if exists {
			storage.data[key] = previous
		} else {
			delete(storage.data, key)
		}
		return nil, err
	}
	return true, nil
}
