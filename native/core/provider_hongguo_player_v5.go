package core

import (
	"bytes"
	"crypto/md5"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/bits"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed assets/hongguo_player_v5.bin
var hongguoPlayerV5Profile []byte

func hongguoPlaybackV5Query(device hongguoPlaybackDevice) url.Values {
	return url.Values{
		"aid": {"8662"}, "app_name": {"novelread"}, "version_code": {"74532"}, "version_name": {"7.4.5.32"},
		"update_version_code": {"74532"}, "manifest_version_code": {"74532"},
		"os": {"android"}, "ssmix": {"a"}, "channel": {"update_64"}, "device_platform": {"android"},
		"device_type": {"25053RT47C"}, "device_brand": {"Redmi"}, "os_version": {"16"}, "os_api": {"36"},
		"ac": {"wifi"}, "language": {"zh"}, "host_abi": {"arm64-v8a"},
		"iid": {device.InstallID}, "cdid": {device.CDID}, "device_id": {device.DeviceID},
	}
}

func (d *Downloader) signHongguoPlaybackV5(request *http.Request, body []byte) error {
	client := d.hongguoClient()
	client.mu.Lock()
	if client.playbackNonce == "" {
		client.playbackNonce, client.playbackStarted = randomHex(12), time.Now().UnixMilli()
	}
	nonce, started := client.playbackNonce, client.playbackStarted
	client.mu.Unlock()
	entropy, err := newHongguoPlaybackEntropy()
	if err != nil {
		return errors.New("红果高清请求签名初始化失败")
	}
	return signHongguoPlaybackV5(request, body, time.Now(), nonce, started, entropy)
}

func hongguoPlayerV5IV(value uint32, data []byte) uint32 {
	for i, current := range data {
		if i&1 == 0 {
			value = value>>4 ^ value ^ value<<6 ^ uint32(current)
		} else {
			value = ^(value>>7 ^ value ^ (uint32(current) | value<<12))
		}
	}
	return value
}

func signHongguoPlaybackV5(request *http.Request, body []byte, now time.Time, processNonce string, processStarted int64, entropy hongguoPlaybackEntropy) error {
	if len(hongguoPlayerV5Profile) != 3428 || processNonce == "" || processStarted <= 0 {
		return errors.New("红果播放签名初始化失败")
	}
	query := request.URL.Query()
	var parts []string
	for _, part := range strings.Split(request.URL.RawQuery, "&") {
		if part != "" && !strings.HasPrefix(part, "_rticket=") {
			parts = append(parts, part)
		}
	}
	base := strings.ReplaceAll(strings.ReplaceAll(strings.Join(parts, "&"), "+", "%20"), "%2A", "*")
	timestamp := uint32(now.Unix())
	digest := md5.Sum(body)
	timeBytes := binary.LittleEndian.AppendUint32(nil, timestamp)
	for offset := int64(0); offset < 1024; offset++ {
		query.Set("_rticket", strconv.FormatInt(now.UnixMilli()+offset, 10))
		raw := base + "&_rticket=" + query.Get("_rticket")
		hash := hongguoSM3([]byte(raw))
		branch := hongguoPlayerV5IV(hongguoPlayerV5IV(hongguoPlayerV5IV(0x20230928, hash[:]), digest[:]), timeBytes) & 15
		if branch != 12 {
			continue
		}
		factor := hongguoPlayerV5Factor(hash, digest, timestamp)
		proto := hongguoPlayerV5Proto(query, timestamp, factor, hash, processNonce, processStarted, entropy.proto)
		request.URL.RawQuery = raw
		request.Header.Set("X-Khronos", strconv.FormatUint(uint64(timestamp), 10))
		request.Header.Set("X-Helios", hongguoPlaybackHeliosWithLicense(timestamp, entropy.helios, "646637794"))
		request.Header.Set("X-Medusa", base64.StdEncoding.EncodeToString(hongguoPlayerV5Signature(proto, hash, factor, timestamp, entropy.hash, entropy.mix)))
		if len(body) > 0 {
			request.Header.Set("Content-Type", "application/json; charset=utf-8")
			request.Header.Set("X-SS-STUB", strings.ToUpper(hex.EncodeToString(digest[:])))
		}
		return nil
	}
	return errors.New("红果播放签名分支搜索失败")
}

func hongguoPlayerV5Factor(query [32]byte, body [16]byte, timestamp uint32) []byte {
	const seed = uint32(0x9d4a97c2)
	count := seed + timestamp
	var constants [64]uint32
	for i := range constants {
		constants[i] = bits.RotateLeft32(binary.LittleEndian.Uint32(hongguoPlayerV5Profile[3168+i*4:]), -int((count+1)&31))
	}
	input := append(append([]byte(nil), query[:]...), body[:]...)
	input = binary.LittleEndian.AppendUint32(input, timestamp)
	for _, value := range hongguoPlayerV5Profile[3424:3428] {
		input = append(input, byte(uint16(value)*257>>((count+2)&7)))
	}
	input = append(input, 0, 0, 0, 0, 0, 0, 1, 0xa0)
	var words [128]uint32
	for i := 0; i < 16; i++ {
		words[i] = binary.BigEndian.Uint32(input[i*4:])
	}
	for i := 0; i < 112; i++ {
		a, b := words[i+1], words[i+14]
		words[i+16] = words[i] + words[i+9] + (bits.RotateLeft32(a, 14) ^ bits.RotateLeft32(a, 25) ^ a>>3) + (bits.RotateLeft32(b, 13) ^ bits.RotateLeft32(b, 15) ^ b>>10)
	}
	var initial [8]uint32
	for i := range initial {
		initial[i] = bits.RotateLeft32(binary.LittleEndian.Uint32(hongguoPlayerV5Profile[3136+i*4:]), -int(count&31))
	}
	current := initial
	for i := uint32(0); i < 96; i++ {
		offset := seed + i
		a, b := current[1], current[3]
		choice := ((current[4] ^ current[0]) & a) ^ current[4]
		first := words[offset&127] + choice + (bits.RotateLeft32(a, 26) ^ bits.RotateLeft32(a, 21) ^ bits.RotateLeft32(a, 7)) + constants[offset&63] + current[6]
		second := (bits.RotateLeft32(b, 30) ^ bits.RotateLeft32(b, 19) ^ bits.RotateLeft32(b, 10)) + ((b & current[5]) | ((b | current[5]) & current[2]))
		previous := current[7]
		current = [8]uint32{current[7], current[0], current[1], current[2], current[3], current[4], current[5], current[6]}
		current[7], current[0] = first+second, previous+first
	}
	var output [32]byte
	for i := range initial {
		binary.BigEndian.PutUint32(output[i*4:], current[i]+initial[i])
	}
	for i := 0; i < 16; i++ {
		output[i] ^= output[i+16]
	}
	return binary.LittleEndian.AppendUint32(output[:16], hongguoMedusaChecksum(output[:16])|0x20)
}

func hongguoPlayerV5Proto(query url.Values, timestamp uint32, factor []byte, queryHash [32]byte, processNonce string, processStarted int64, random uint32) []byte {
	deviceID, version := query.Get("device_id"), query.Get("version_name")
	device := hongguoProto(nil).
		integer(1, 1).integer(2, 2).text(3, "8662").text(4, deviceID).
		text(5, processNonce).text(6, "!noperm!").text(12, "Asia/Shanghai,8").text(13, "zh_CN").
		text(22, query.Get("os_version")).integer(25, processStarted).
		text(30, query.Get("device_type")).text(31, "HONOR").text(32, query.Get("device_type")).text(34, "HONOR")
	environment := hongguoProto(nil).text(6, "v04.10.03.04-bugfix").text(8, query.Get("channel")).bytes(12, device).text(14, version)
	request := hongguoProto(nil).integer(1, 1).integer(2, 1).integer(3, 1).integer(5, 1)
	return hongguoProto(nil).
		bytes(1, hongguoPlayerV5Profile[32:48]).integer(2, 5).integer(3, int64(random)).text(4, "8662").
		text(5, deviceID).text(6, "646637794").text(7, version).text(8, "v04.10.03-ml-android").
		integer(9, 0x040a0300).bytes(10, make([]byte, 8)).integer(12, int64(timestamp)).bytes(13, factor).
		bytes(14, queryHash[:6]).bytes(15, request).integer(17, int64(timestamp)).text(20, "none").
		integer(21, 312).bytes(23, environment).
		text(24, `{"cmr":16777216,"cmr2":16777216,"un_h":11,"vpn":0,"kd":0,"dyn":"","do":1,"tk":true}`)
}

func hongguoPlayerV5Signature(proto []byte, query [32]byte, factor []byte, timestamp, nonce, random uint32) []byte {
	material := hongguoPlayerV5Profile[:32]
	input := binary.LittleEndian.AppendUint32(append([]byte(nil), material...), nonce)
	key := hongguoSM3(append(input, material...))
	value := nonce >> 16 & 255
	seed := binary.LittleEndian.AppendUint32(nil, ^((value<<11 | nonce>>24) ^ value ^ value>>5))
	mixed := append(make([]byte, 8), hongguoMedusaMix(proto, key)...)
	for i, j := 0, len(mixed)-1; i < j; i, j = i+1, j-1 {
		mixed[i], mixed[j] = mixed[j], mixed[i]
	}
	for i := range mixed {
		mixed[i] ^= seed[(^i)&3]
	}
	check := uint32(0x18000001) | uint32(query[0]&63)<<14 | uint32(factor[0]&63)<<8
	packed := binary.LittleEndian.AppendUint32([]byte{0xca}, random)
	packed = binary.LittleEndian.AppendUint32(packed, check)
	packed = append(packed, mixed...)
	packed = append(packed, byte(nonce>>16), byte(nonce>>24))
	lane := [8]uint{6, 5, 3, 4, 2, 7, 1, 0}
	positions := [8]uint{1, 7, 3, 6, 2, 0, 4, 5}
	plain := make([]byte, 31)
	for i := 0; i < 248; i++ {
		plain[i/8] |= (packed[i] >> lane[i%8] & 1) << positions[i%8]
	}
	ciphertext := hongguoPlayerV5Transform(plain, md5.Sum(material[:16]), md5.Sum(material[16:]), int(timestamp&3))
	for i := 0; i < 248; i++ {
		mask := byte(1 << lane[i%8])
		packed[i] = packed[i]&^mask | (ciphertext[i/8]>>positions[i%8]&1)<<lane[i%8]
	}
	header := binary.LittleEndian.AppendUint32(nil, 5)
	header = append(header, hongguoPlayerV5Profile[32:48]...)
	for i := range header {
		header[i] ^= byte(timestamp >> ((i & 3) * 8))
	}
	header = append(header, byte(nonce), byte(nonce>>8), 0, 1, ciphertext[31])
	return append(header, packed...)
}

func hongguoPlayerV5Transform(plain []byte, key, iv [16]byte, branch int) []byte {
	sbox := hongguoPlayerV5Profile[48+branch*256 : 48+(branch+1)*256]
	initial := binary.LittleEndian.Uint32(hongguoPlayerV5Profile[1072+branch*4:])
	permutation := [4][4]int{{2, 0, 3, 1}, {1, 3, 2, 0}, {3, 2, 1, 0}, {2, 3, 1, 0}}[branch]
	order := [4][16]int{
		{0, 9, 14, 15, 4, 13, 2, 7, 8, 1, 6, 3, 12, 5, 10, 11},
		{0, 9, 14, 11, 4, 13, 2, 3, 8, 1, 6, 15, 12, 5, 10, 7},
		{0, 9, 14, 3, 4, 13, 2, 15, 8, 1, 6, 11, 12, 5, 10, 7},
		{0, 9, 14, 15, 4, 13, 2, 3, 8, 1, 6, 11, 12, 5, 10, 7},
	}[branch]
	var expanded [48]byte
	for i := 0; i < 16; i++ {
		expanded[i] = key[i] ^ byte(initial>>(8*(i%4)))
	}
	for i, round := 4, uint(8); i < 12; i, round = i+1, round+2 {
		index := 4 * (i - 1)
		a, b, c, d := expanded[index], expanded[index+1], expanded[index+2], expanded[index+3]
		if i&3 == 0 {
			a, b, c, d = byte(initial>>(round&24))^sbox[b], sbox[c], sbox[d], sbox[a]
		}
		for j, value := range [4]byte{a, b, c, d} {
			expanded[index+4+j] = value ^ expanded[index-12+j]
		}
	}
	padding := 16 - len(plain)%16
	source := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(padding)}, padding)...)
	output := make([]byte, 0, len(source))
	for offset := 0; offset < len(source); offset += 16 {
		var state [16]byte
		for i := range state {
			state[i] = source[offset+i] ^ iv[i]
		}
		state = hongguoMedusaCipherBlockWithOrder(state, expanded, sbox, permutation, order)
		output = append(output, state[:]...)
		iv = state
	}
	return output
}
