package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const hongguoDeviceRegisterURL = "https://log5-applog-lf.fqnovel.com/service/2/device_register/"

type hongguoPlaybackDevice struct {
	DeviceID     string
	InstallID    string
	CDID         string
	RegisteredAt time.Time
}

type hongguoDeviceCall struct {
	done   chan struct{}
	device hongguoPlaybackDevice
	err    error
}

func (d *Downloader) hongguoPlaybackSession(ctx context.Context, rejectedID string) (hongguoPlaybackDevice, error) {
	if err := ctx.Err(); err != nil {
		return hongguoPlaybackDevice{}, err
	}
	client := d.hongguoClient()
	client.mu.Lock()
	device := client.playbackDevice
	if pending := client.devicePending; pending != nil {
		client.mu.Unlock()
		select {
		case <-ctx.Done():
			return hongguoPlaybackDevice{}, ctx.Err()
		case <-pending.done:
			if (errors.Is(pending.err, context.Canceled) || errors.Is(pending.err, context.DeadlineExceeded)) && ctx.Err() == nil {
				return d.hongguoPlaybackSession(ctx, rejectedID)
			}
			return pending.device, pending.err
		}
	}
	if device.DeviceID != "" && (rejectedID == "" || device.DeviceID != rejectedID) {
		client.mu.Unlock()
		return device, nil
	}
	if rejectedID == "" {
		device = hongguoPlaybackDevice{DeviceID: "1624456208323876", InstallID: "1624456208327972", CDID: "91d56f7e-c027-4ce9-9a3c-229d59a13c3b"}
		client.playbackDevice = device
		client.mu.Unlock()
		return device, nil
	}
	pending := &hongguoDeviceCall{done: make(chan struct{})}
	client.devicePending = pending
	client.mu.Unlock()

	device, err := d.registerHongguoPlaybackDevice(ctx)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	client.mu.Lock()
	if err == nil {
		client.playbackDevice = device
	}
	pending.device, pending.err = device, err
	client.devicePending = nil
	close(pending.done)
	client.mu.Unlock()
	return device, err
}

func encryptHongguoRegistration(body, random []byte) ([]byte, error) {
	if len(random) != 32 {
		return nil, errors.New("红果设备注册随机种子无效")
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	salt, _ := hex.DecodeString("4dd4c2e6b83162090e52b3c7a6733ba41cb2462b829ab58a196b39db57177524f49baf7f08e8d68d26a72e37c1a95a2f1f05a51892aef2949732b62a38aadd58")
	first := sha512.Sum512(random)
	derived := sha512.Sum512(append(first[:], salt...))
	block, err := aes.NewCipher(derived[:16])
	if err != nil {
		return nil, err
	}
	digest := sha512.Sum512(compressed.Bytes())
	plain := append(digest[:], compressed.Bytes()...)
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(padding)}, padding)...)
	wire := append([]byte{0x74, 0x63, 5, 0x10, 0, 0}, random...)
	ciphertext := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, derived[16:32]).CryptBlocks(ciphertext, plain)
	return append(wire, ciphertext...), nil
}

func (d *Downloader) registerHongguoPlaybackDevice(ctx context.Context) (hongguoPlaybackDevice, error) {
	openUDID, clientUDID, cdid, requestID := randomHex(8), uuidLike(), uuidLike(), uuidLike()
	if openUDID == "" || clientUDID == "" || cdid == "" || requestID == "" {
		return hongguoPlaybackDevice{}, errors.New("红果设备注册初始化失败")
	}
	now := time.Now().UnixMilli()
	body, err := json.Marshal(map[string]any{
		"magic_tag": "ss_app_log", "_gen_time": now,
		"header": map[string]any{
			"display_name": "红果免费短剧", "aid": 8662, "app_version": "7.4.3.32", "app_version_minor": "7.4.3.32",
			"version_code": 74332, "manifest_version_code": 74332, "update_version_code": 74332,
			"channel": "update_64", "package": "com.phoenix.read", "sdk_version": "3.7.0-rc.34-fanqie-xiaoshuo",
			"sdk_target_version": 29, "git_hash": "3a88f4e", "os": "Android", "os_version": "16", "os_api": 36,
			"device_model": "25053RT47C", "device_brand": "Redmi", "device_manufacturer": "Redmi", "cpu_abi": "arm64-v8a",
			"release_build": "b5e187f", "density_dpi": 520, "display_density": "mdpi", "resolution": "1280x2772",
			"language": "zh", "timezone": 8, "access": "wifi", "not_request_sender": 0, "carrier": "CHINA MOBILE", "mcc_mnc": "46000",
			"rom": "eng.root.20231116.160340", "rom_version": "W528JS release-keys", "cdid": cdid,
			"sig_hash": "56a962410c494bbaf0b58dba20cae56f", "openudid": openUDID, "clientudid": clientUDID,
			"ipv6_list": []string{}, "region": "CN", "tz_name": "Asia/Shanghai", "tz_offset": 28800, "sim_region": "cn",
			"sim_serial_number": []string{}, "oaid_may_support": false, "req_id": requestID, "device_platform": "android",
			"custom":                map[string]any{"account_region_src": "fallback", "account_region": "cn", "host_bit": 64, "dragon_device_type": "phone"},
			"pre_installed_channel": "", "apk_first_install_time": now, "is_system_app": 0, "sdk_flavor": "china", "guest_mode": 0,
		},
	})
	if err != nil {
		return hongguoPlaybackDevice{}, err
	}
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return hongguoPlaybackDevice{}, errors.New("红果设备注册初始化失败")
	}
	wire, err := encryptHongguoRegistration(body, entropy[:])
	if err != nil {
		return hongguoPlaybackDevice{}, err
	}
	stub := md5.Sum(wire)
	client := d.hongguoClient()
	client.mu.Lock()
	primary := client.deviceRegisterURL
	client.mu.Unlock()
	addresses := []string{primary}
	if primary == hongguoDeviceRegisterURL {
		addresses = append(addresses, "https://log5-applog-hl.fqnovel.com/service/2/device_register/")
	}
	var lastErr error
	for _, address := range addresses {
		if err := ctx.Err(); err != nil {
			return hongguoPlaybackDevice{}, err
		}
		query := url.Values{
			"tt_data": {"a"}, "cronet_version": {"8d40f833_2026-03-03"},
			"ttnet_version": {"4.2.243.31-douyin"}, "use_store_region_cookie": {"1"},
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address+"?"+query.Encode(), bytes.NewReader(wire))
		if err != nil {
			return hongguoPlaybackDevice{}, err
		}
		request.Header.Set("User-Agent", "com.phoenix.read/74332 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)")
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/octet-stream;tt-data=a")
		for key, value := range map[string]string{
			"log-encode-type": "gzip", "x-ss-dp": "8662", "x-ss-req-ticket": strconv.FormatInt(now, 10),
			"x-vc-bdturing-sdk-version": "4.0.3.cn", "lc": "101", "sdk-version": "2", "passport-sdk-version": "5051452",
			"x-neptune": "-8|50:51:59:30:40:47:49:39", "x-ss-stub": strings.ToUpper(hex.EncodeToString(stub[:])),
		} {
			request.Header.Set(key, value)
		}
		response, err := d.doCatalogRequestWithTimeout(request, 10*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		content, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		response.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if response.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("红果设备注册 HTTP %d", response.StatusCode)
			continue
		}
		if len(content) > 64<<10 {
			lastErr = errors.New("红果设备注册响应过大")
			continue
		}
		var result map[string]any
		decoder := json.NewDecoder(bytes.NewReader(content))
		decoder.UseNumber()
		if decoder.Decode(&result) != nil || result == nil {
			lastErr = errors.New("红果设备注册返回格式异常")
			continue
		}
		if code := mapString(result, "code", "Code"); code != "" && code != "0" {
			lastErr = errors.New("红果设备注册未成功")
			continue
		}
		device := hongguoPlaybackDevice{
			DeviceID: mapString(result, "device_id_str", "device_id"), InstallID: mapString(result, "install_id_str", "install_id", "iid"), CDID: cdid, RegisteredAt: time.Now(),
		}
		valid := true
		for _, value := range []string{device.DeviceID, device.InstallID} {
			valid = valid && hongguoNumericID.MatchString(value) && strings.TrimLeft(value, "0") != ""
		}
		if !valid {
			lastErr = errors.New("红果设备注册未返回有效标识")
			continue
		}
		return device, nil
	}
	return hongguoPlaybackDevice{}, lastErr
}
