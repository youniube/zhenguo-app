package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHongguoPlaybackV5GoldenSignature(t *testing.T) {
	const query = "aid=8662&app_name=novelread&version_code=74532&version_name=7.4.5.32&channel=update_64&device_type=25053RT47C&os_version=16&iid=1000000000000002&cdid=00000000-0000-4000-8000-000000000001&device_id=1000000000000001"
	request, err := http.NewRequest(http.MethodPost, "https://media.example.test/model?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	entropy := hongguoPlaybackEntropy{proto: 0x04030201, helios: 0x08070605, hash: 0x0c0b0a09, mix: 0x100f0e0d}
	if err := signHongguoPlaybackV5(request, []byte(`{"test":1}`), time.UnixMilli(1795500000123), "fixedProcessNonce_000123", 1700000000000, entropy); err != nil {
		t.Fatal(err)
	}
	if request.URL.RawQuery != query+"&_rticket=1795500000150" || request.Header.Get("X-Khronos") != "1795500000" {
		t.Fatalf("signature did not bind the final ticket and exact query: %s", request.URL.RawQuery)
	}
	if request.Header.Get("X-Helios") != "BQYHCBASuL65vfZGYSox1hnwyZB2YUGk7FjoLSo2Vo/XGzDK" || request.Header.Get("X-SS-STUB") != "44E7A186DB2C24F55E9BF22E427DF2AD" {
		t.Fatal("playback body digest or Helios profile differs from the synthetic vector")
	}
	const medusa = "5ScFa81sSqGpUggo35KrR8JKyT0JCgABMootBg8UAf0DWL+Z40FS4c6If5a4H+wLyhAjkaSOe8V2FEY2SGCKlwmL+YJosK5cW72mO/hD6eHlyWO4o4EmOONZ/SKUpJ7TrWfi9KTjgndRtWFz0rpClBmfZC+f7hu1RqMhCvtT4AMPaKoe9fW3/VEoyWOHTRCK/s5uTbm0Qyv0gZARqU+9S2uBEHLTFHGFP/PsZr8PDWzWv2c6h3xGtfWZTbSa3de8S9aSPs0Z0rUNPcEMNHSO0t+G2fPEV0V0/nc7o0vZtXFDixR6j9io+h8402vfwu7Y8gNKqyOtN4T1QE8FxjlbD3X38iNMusJ3Pi3ZGIQBz6hVjmhIwm+exmTmj6t8ORR/gA6CndcJIqcpDq3kYBH7WqA8xzBNN1bFduUFn43Dtklvz4jhWPJo0zpGB9cHBX3Z8bKqWidiod226NGxOac+a4vh9Lyg3mYT6yw5ZKZ7Rdfo4OfFZv2kPgTPZ7s0iqoEmMMEsBNseX/DEtmssN3Ebd2IJosc3kBCF+JevSs6YPzUCwAKFZp7N5G7arc/0Es7r+GImcAlxk2JfcOKoSFhbikrGYaX1qYtWk69UZRiExQIqImvfmUVMytS/k/9VHX9FpmY/6f4//+n+P8LDA=="
	if request.Header.Get("X-Medusa") != medusa {
		actual, _ := base64.StdEncoding.DecodeString(request.Header.Get("X-Medusa"))
		want, _ := base64.StdEncoding.DecodeString(medusa)
		t.Fatalf("Medusa V5 differs from the independent synthetic vector: actual=%x expected=%x", sha256.Sum256(actual), sha256.Sum256(want))
	}
	for _, legacy := range []string{"X-Argus", "X-Ladon", "X-Gorgon"} {
		if request.Header.Get(legacy) != "" {
			t.Fatalf("unexpected legacy header: %s", legacy)
		}
	}
}

func TestHongguoPlaybackV5RejectsMissingProcessState(t *testing.T) {
	request, _ := http.NewRequest(http.MethodGet, "https://media.example.test/model?aid=8662", nil)
	if err := signHongguoPlaybackV5(request, nil, time.Now(), "", 0, hongguoPlaybackEntropy{}); err == nil {
		t.Fatal("uninitialized signing process state was accepted")
	}
	if request.Header.Get("X-Medusa") != "" {
		t.Fatal("an invalid signing attempt installed a signature")
	}
}

func TestHongguoPlaybackV5ProfileIntegrity(t *testing.T) {
	if len(hongguoPlayerV5Profile) != 3428 {
		t.Fatal("playback protocol constants are incomplete")
	}
	digest := sha256.Sum256(hongguoPlayerV5Profile)
	if hex.EncodeToString(digest[:]) != "03b00d8fd56ec5d39fe63003906d1fe554e6d4edccc8c6b0525304cc378d1cad" {
		t.Fatal("playback profile differs from the supplied script")
	}
}

func TestHongguoPlaybackV5TransformReferenceBranches(t *testing.T) {
	for _, sample := range []struct {
		branch                   int
		key, iv, plain, expected string
	}{
		{2, "AAECAwQFBgcICQoLDA0ODw==", "8PHy8/T19vf4+fr7/P3+/w==", "UFFSU1RVVldYWVpbXF1eX2BhYmNkZWZnaGlqa2xtbg==", "1c1a772c33d19c95d103f5e26a89e188c088023668f3fc4feca7d3852adc99e6"},
		{0, "BwgJCgsMDQ4PEBESExQVFg==", "+/z9/v8AAQIDBAUGBwgJCg==", "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1+fw==", "098196e2f0f05cb57f10575bb00c2d40d73d4a0184fb300dd9859620266ecba3"},
		{1, "BwgJCgsMDQ4PEBESExQVFg==", "+/z9/v8AAQIDBAUGBwgJCg==", "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1+fw==", "9523b47c6c06a4f09791db214743ff13c453c67cc3eec0406b07aab3829788e0"},
		{3, "BwgJCgsMDQ4PEBESExQVFg==", "+/z9/v8AAQIDBAUGBwgJCg==", "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1+fw==", "808b506fc3b4427de88bfebb040efb07ff70f8a14ca5ffcc1beb902c73217df7"},
	} {
		key, _ := base64.StdEncoding.DecodeString(sample.key)
		iv, _ := base64.StdEncoding.DecodeString(sample.iv)
		plain, _ := base64.StdEncoding.DecodeString(sample.plain)
		actual := sha256.Sum256(hongguoPlayerV5Transform(plain, [16]byte(key), [16]byte(iv), sample.branch))
		if hex.EncodeToString(actual[:]) != sample.expected {
			t.Errorf("V5 transform branch %d differs from the independent synthetic vector", sample.branch)
		}
	}
}

func readHongguoRegistrationFixture(t *testing.T, request *http.Request) map[string]any {
	t.Helper()
	wire, err := io.ReadAll(io.LimitReader(request.Body, 1<<20))
	if err != nil || len(wire) < 54 || !bytes.Equal(wire[:6], []byte{0x74, 0x63, 5, 0x10, 0, 0}) || (len(wire)-38)%16 != 0 {
		t.Fatalf("registration wire format is invalid: length=%d error=%v", len(wire), err)
	}
	digest := md5.Sum(wire)
	if request.Header.Get("X-SS-STUB") != strings.ToUpper(hex.EncodeToString(digest[:])) {
		t.Fatal("registration signature does not bind the transmitted bytes")
	}
	salt, _ := hex.DecodeString("4dd4c2e6b83162090e52b3c7a6733ba41cb2462b829ab58a196b39db57177524f49baf7f08e8d68d26a72e37c1a95a2f1f05a51892aef2949732b62a38aadd58")
	first := sha512.Sum512(wire[6:38])
	derived := sha512.Sum512(append(first[:], salt...))
	block, _ := aes.NewCipher(derived[:16])
	plain := make([]byte, len(wire)-38)
	cipher.NewCBCDecrypter(block, derived[16:32]).CryptBlocks(plain, wire[38:])
	plain, err = pkcs7Unpad(plain, 16)
	if err != nil || len(plain) < 64 {
		t.Fatal("registration payload padding is invalid")
	}
	checksum := sha512.Sum512(plain[64:])
	if !bytes.Equal(plain[:64], checksum[:]) {
		t.Fatal("registration compressed-body checksum differs")
	}
	compressed, err := gzip.NewReader(bytes.NewReader(plain[64:]))
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	var body map[string]any
	decoder := json.NewDecoder(compressed)
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestHongguoPlaybackV5VideoTabFallback(t *testing.T) {
	models, tabs, registrations := 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/novel/player/multi_video_model/preload/v1":
			models++
			_, _ = io.WriteString(writer, `{"code":0,"data":{}}`)
		case "/reading/bookapi/video_tab/multi_video_model/v1/":
			tabs++
			if request.Method != http.MethodGet || request.URL.Query().Get("video_id") != "800001" || request.URL.Query().Get("device_level") != "1" || request.Header.Get("X-SS-STUB") != "" || request.Header.Get("Content-Encoding") != "" || request.Header.Get("X-Medusa") == "" {
				t.Error("video tab did not sign the requested episode as a bodyless GET")
			}
			_, _ = io.WriteString(writer, `{"code":0,"data":{"video_model_data":{"800001":{"video_model":{"video_list":{"1080p":{"main_url":"https://media.example.test/episode.mp4","codec_type":"h264"}}}}}}}`)
		default:
			registrations++
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	d := &Downloader{cfg: Config{Retries: 1}, client: server.Client(), limiter: newRequestLimiter(1, 0)}
	d.hongguoClient().baseURL = server.URL
	d.hongguoClient().deviceRegisterURL = server.URL + "/register"
	media, err := d.resolveHongguoAppMedia(context.Background(), "800001")
	if err != nil || media.Quality != 1080 || models != 1 || tabs != 1 || registrations != 0 {
		t.Fatalf("alternate playback route did not recover the same episode: model=%d tab=%d registration=%d error=%v", models, tabs, registrations, err)
	}
}

func TestHongguoPlaybackV5ResponseBucketsAndErrorCodes(t *testing.T) {
	model := map[string]any{"video_list": map[string]any{"720p": map[string]any{"main_url": "https://media.example.test/episode.mp4"}}}
	entry := map[string]any{"800001": map[string]any{"video_model": model}}
	for _, bucket := range []string{"1004", "video_model_data"} {
		content, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{bucket: entry}})
		if _, err := parseHongguoPlaybackModel(content, "800001"); err != nil {
			t.Fatalf("requested episode was lost in %s: %v", bucket, err)
		}
		if _, err := parseHongguoPlaybackModel(content, "800002"); err == nil {
			t.Fatalf("foreign episode was accepted from %s", bucket)
		}
	}
	content, _ := json.Marshal(map[string]any{"code": 0, "BaseResp": map[string]any{"StatusCode": 1}, "data": entry})
	if _, err := parseHongguoPlaybackModel(content, "800001"); err == nil {
		t.Fatal("BaseResp failure was ignored")
	}
}
