package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"strings"
	"unicode"
)

func idjDecode(text, encoding string) ([]byte, error) {
	switch strings.ToLower(encoding) {
	case "", "utf8", "utf-8", "text":
		return []byte(text), nil
	case "hex":
		return hex.DecodeString(text)
	case "base64", "base64url":
		text = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, text)
		text = strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(text), "=")
		return base64.RawStdEncoding.DecodeString(text)
	default:
		return nil, errors.New("E_PARSE|插件字节编码不受支持")
	}
}

func idjEncode(data []byte, encoding string) (string, error) {
	switch strings.ToLower(encoding) {
	case "", "utf8", "utf-8", "text":
		return string(data), nil
	case "hex":
		return hex.EncodeToString(data), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(data), nil
	case "base64url":
		return base64.RawURLEncoding.EncodeToString(data), nil
	default:
		return "", errors.New("E_PARSE|插件字节编码不受支持")
	}
}

func idjCrypto(operation string, args []json.RawMessage) (any, error) {
	switch operation {
	case "codec.convert":
		data, err := idjDecode(idjStringArg(args, 0), idjStringArg(args, 1))
		if err != nil {
			return nil, err
		}
		return idjEncode(data, idjStringArg(args, 2))
	case "crypto.aes":
		return idjAES(args[0])
	case "crypto.random":
		var size int
		if err := json.Unmarshal(args[0], &size); err != nil || size < 1 || size > 1024 {
			return nil, errors.New("E_PARSE|插件随机数长度无效")
		}
		value := make([]byte, size)
		if _, err := rand.Read(value); err != nil {
			return nil, err
		}
		return hex.EncodeToString(value), nil
	case "crypto.hash", "crypto.hmac":
		var create func() hash.Hash
		switch idjStringArg(args, 0) {
		case "md5":
			create = md5.New
		case "sha1":
			create = sha1.New
		case "sha256":
			create = sha256.New
		case "sha512":
			create = sha512.New
		default:
			return nil, errors.New("E_UNSUPPORTED|插件哈希算法不受支持")
		}
		var options struct {
			In  string `json:"in"`
			Out string `json:"out"`
			Key string `json:"keyEncoding"`
		}
		var digest hash.Hash
		dataIndex := 1
		if operation == "crypto.hmac" {
			if len(args) > 3 {
				_ = json.Unmarshal(args[3], &options)
			}
			key, err := idjDecode(idjStringArg(args, 1), options.Key)
			if err != nil {
				return nil, err
			}
			digest, dataIndex = hmac.New(create, key), 2
		} else {
			if len(args) > 2 {
				_ = json.Unmarshal(args[2], &options)
			}
			digest = create()
		}
		value, err := idjDecode(idjStringArg(args, dataIndex), options.In)
		if err != nil {
			return nil, err
		}
		_, _ = digest.Write(value)
		return idjEncode(digest.Sum(nil), firstNonEmpty(options.Out, "hex"))
	}
	return nil, errors.New("E_UNSUPPORTED|插件加密操作不受支持")
}

func idjAES(raw json.RawMessage) (any, error) {
	var o struct {
		Op          string `json:"op"`
		Mode        string `json:"mode"`
		Padding     string `json:"padding"`
		Key         string `json:"key"`
		KeyEncoding string `json:"keyEncoding"`
		IV          string `json:"iv"`
		IVEncoding  string `json:"ivEncoding"`
		Data        string `json:"data"`
		In          string `json:"in"`
		Out         string `json:"out"`
		AAD         string `json:"aad"`
		AADEncoding string `json:"aadEncoding"`
	}
	if err := json.Unmarshal(raw, &o); err != nil || (o.Op != "encrypt" && o.Op != "decrypt") {
		return nil, errors.New("E_PARSE|插件 AES 参数无效")
	}
	data, err := idjDecode(o.Data, o.In)
	if err != nil {
		return nil, err
	}
	key, err := idjDecode(o.Key, o.KeyEncoding)
	if err != nil {
		return nil, err
	}
	iv, err := idjDecode(o.IV, o.IVEncoding)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	encrypt := o.Op == "encrypt"
	switch o.Mode {
	case "gcm":
		aad, err := idjDecode(o.AAD, o.AADEncoding)
		if err != nil {
			return nil, err
		}
		if len(iv) < 8 || len(iv) > 32 {
			return nil, errors.New("E_PARSE|插件 AES-GCM 向量无效")
		}
		gcm, err := cipher.NewGCMWithNonceSize(block, len(iv))
		if err != nil {
			return nil, err
		}
		if encrypt {
			data = gcm.Seal(nil, iv, data, aad)
		} else {
			data, err = gcm.Open(nil, iv, data, aad)
			if err != nil {
				return nil, err
			}
		}
	case "ctr":
		if len(iv) != aes.BlockSize {
			return nil, errors.New("E_PARSE|插件 AES-CTR 向量无效")
		}
		cipher.NewCTR(block, iv).XORKeyStream(data, data)
	case "cbc", "ecb":
		padded := firstNonEmpty(o.Padding, "pkcs7") == "pkcs7"
		if encrypt && padded {
			amount := aes.BlockSize - len(data)%aes.BlockSize
			for i := 0; i < amount; i++ {
				data = append(data, byte(amount))
			}
		}
		if len(data) == 0 || len(data)%aes.BlockSize != 0 {
			return nil, errors.New("E_PARSE|插件 AES 数据长度无效")
		}
		if o.Mode == "cbc" {
			if len(iv) != aes.BlockSize {
				return nil, errors.New("E_PARSE|插件 AES-CBC 向量无效")
			}
			if encrypt {
				cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)
			} else {
				cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
			}
		} else {
			for i := 0; i < len(data); i += aes.BlockSize {
				chunk := data[i : i+aes.BlockSize]
				if encrypt {
					block.Encrypt(chunk, chunk)
				} else {
					block.Decrypt(chunk, chunk)
				}
			}
		}
		if !encrypt && padded {
			amount := int(data[len(data)-1])
			if amount == 0 || amount > aes.BlockSize {
				return nil, errors.New("E_PARSE|插件 AES 填充无效")
			}
			for _, b := range data[len(data)-amount:] {
				if int(b) != amount {
					return nil, errors.New("E_PARSE|插件 AES 填充无效")
				}
			}
			data = data[:len(data)-amount]
		}
	default:
		return nil, errors.New("E_UNSUPPORTED|插件 AES 模式不受支持")
	}
	return idjEncode(data, o.Out)
}
