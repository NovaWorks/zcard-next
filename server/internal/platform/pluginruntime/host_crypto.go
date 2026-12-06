package pluginruntime

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"hash"
	"unicode/utf8"

	"github.com/dop251/goja"
)

// RSA 密钥长度范围：下限与 Go 标准库一致（部分老上游仍用 1024 位），上限防止在预算暂停期间占用大量 CPU。
const (
	minRSABits = 1024
	maxRSABits = 4096
)

var hashAlgs = map[string]func() hash.Hash{"md5": md5.New, "sha1": sha1.New, "sha256": sha256.New, "sha512": sha512.New}

var rsaAlgs = map[string]crypto.Hash{"sha1": crypto.SHA1, "sha256": crypto.SHA256, "sha512": crypto.SHA512}

// decode 按 enc（utf8、hex、base64）把脚本给的文本转成字节。
func decode(data, enc string) []byte {
	switch enc {
	case "utf8":
		return []byte(data)
	case "hex":
		b, err := hex.DecodeString(data)
		if err != nil {
			throwHost(hostBadEncoding, "invalid hex")
		}
		return b
	case "base64":
		b, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			throwHost(hostBadEncoding, "invalid base64")
		}
		return b
	}
	throwHost(hostRequestInvalid, "unknown encoding")
	return nil
}

// encode 按 enc 把字节转成文本；转 utf8 时字节必须是合法 UTF-8。
func encode(b []byte, enc string) string {
	switch enc {
	case "utf8":
		if !utf8.Valid(b) {
			throwHost(hostBadEncoding, "data is not UTF-8")
		}
		return string(b)
	case "hex":
		return hex.EncodeToString(b)
	case "base64":
		return base64.StdEncoding.EncodeToString(b)
	}
	throwHost(hostRequestInvalid, "unknown encoding")
	return ""
}

func (s *hostState) installEncoding(o *goja.Object) error {
	s.define(o, "convert", func(call goja.FunctionCall) goja.Value {
		data, from, to := argText(call.Argument(0)), argText(call.Argument(1)), argText(call.Argument(2))
		return s.vm.ToValue(encode(decode(data, from), to))
	})
	return nil
}

func hashFunc(alg string) func() hash.Hash {
	h, ok := hashAlgs[alg]
	if !ok {
		throwHost(hostRequestInvalid, "unknown hash algorithm")
	}
	return h
}

func (s *hostState) installCrypto(o *goja.Object) error {
	s.define(o, "hash", func(call goja.FunctionCall) goja.Value {
		h := hashFunc(argText(call.Argument(0)))()
		h.Write(decode(argText(call.Argument(1)), optText(call.Argument(2), "utf8")))
		return s.vm.ToValue(hex.EncodeToString(h.Sum(nil)))
	})
	s.define(o, "hmac", func(call goja.FunctionCall) goja.Value {
		newHash := hashFunc(argText(call.Argument(0)))
		key := decode(argText(call.Argument(1)), optText(call.Argument(3), "utf8"))
		m := hmac.New(newHash, key)
		m.Write(decode(argText(call.Argument(2)), optText(call.Argument(4), "utf8")))
		return s.vm.ToValue(hex.EncodeToString(m.Sum(nil)))
	})
	s.define(o, "aes", func(call goja.FunctionCall) goja.Value {
		op, mode := argText(call.Argument(0)), argText(call.Argument(1))
		key := decode(argText(call.Argument(2)), "base64")
		iv := decode(argText(call.Argument(3)), "base64")
		data := decode(argText(call.Argument(4)), "base64")
		var aad []byte
		if !goja.IsUndefined(call.Argument(5)) {
			aad = decode(argText(call.Argument(5)), "base64")
		}
		return s.vm.ToValue(encode(aesCrypt(op, mode, key, iv, data, aad, !goja.IsUndefined(call.Argument(5))), "base64"))
	})
	s.define(o, "rsaSign", func(call goja.FunctionCall) goja.Value {
		h := rsaHash(argText(call.Argument(0)))
		key := rsaPrivateKey(argText(call.Argument(1)))
		digest := h.New()
		digest.Write(decode(argText(call.Argument(2)), optText(call.Argument(3), "utf8")))
		sig, err := rsa.SignPKCS1v15(nil, key, h, digest.Sum(nil))
		if err != nil {
			throwHost(hostRequestInvalid, "signing failed")
		}
		return s.vm.ToValue(encode(sig, "base64"))
	})
	s.define(o, "rsaVerify", func(call goja.FunctionCall) goja.Value {
		h := rsaHash(argText(call.Argument(0)))
		key := rsaPublicKey(argText(call.Argument(1)))
		digest := h.New()
		digest.Write(decode(argText(call.Argument(2)), optText(call.Argument(4), "utf8")))
		sig := decode(argText(call.Argument(3)), "base64")
		return s.vm.ToValue(rsa.VerifyPKCS1v15(key, h, digest.Sum(nil), sig) == nil)
	})
	s.define(o, "equal", func(call goja.FunctionCall) goja.Value {
		a, b := argText(call.Argument(0)), argText(call.Argument(1))
		return s.vm.ToValue(subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1)
	})
	s.define(o, "randomHex", func(call goja.FunctionCall) goja.Value {
		b := make([]byte, argInt(call.Argument(0), 1, 64))
		_, _ = rand.Read(b)
		return s.vm.ToValue(hex.EncodeToString(b))
	})
	return nil
}

// aesCrypt：CBC 用 PKCS#7 填充、IV 16 字节；GCM 的密文末尾带 16 字节标签，nonce 长度不为零即可。
// 解密失败（填充或标签不对）统一报同一条固定信息。
func aesCrypt(op, mode string, key, iv, data, aad []byte, hasAAD bool) []byte {
	block, err := aes.NewCipher(key)
	if err != nil {
		throwHost(hostRequestInvalid, "invalid AES key")
	}
	if op != "encrypt" && op != "decrypt" {
		throwHost(hostRequestInvalid, "unknown AES operation")
	}
	switch mode {
	case "cbc":
		if hasAAD || len(iv) != aes.BlockSize {
			throwHost(hostRequestInvalid, "invalid CBC parameters")
		}
		if op == "encrypt" {
			pad := aes.BlockSize - len(data)%aes.BlockSize
			plain := append(bytes.Clone(data), bytes.Repeat([]byte{byte(pad)}, pad)...)
			out := make([]byte, len(plain))
			cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, plain)
			return out
		}
		if len(data) == 0 || len(data)%aes.BlockSize != 0 {
			throwHost(hostRequestInvalid, "decryption failed")
		}
		out := make([]byte, len(data))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
		pad := int(out[len(out)-1])
		if pad == 0 || pad > aes.BlockSize || !bytes.Equal(out[len(out)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
			throwHost(hostRequestInvalid, "decryption failed")
		}
		return out[:len(out)-pad]
	case "gcm":
		if len(iv) == 0 {
			throwHost(hostRequestInvalid, "invalid GCM parameters")
		}
		g, err := cipher.NewGCMWithNonceSize(block, len(iv))
		if err != nil {
			throwHost(hostRequestInvalid, "invalid GCM parameters")
		}
		if op == "encrypt" {
			return g.Seal(nil, iv, data, aad)
		}
		out, err := g.Open(nil, iv, data, aad)
		if err != nil {
			throwHost(hostRequestInvalid, "decryption failed")
		}
		return out
	}
	throwHost(hostRequestInvalid, "unknown AES mode")
	return nil
}

func rsaHash(alg string) crypto.Hash {
	h, ok := rsaAlgs[alg]
	if !ok {
		throwHost(hostRequestInvalid, "unknown signature algorithm")
	}
	return h
}

// rsaPrivateKey 接受 PKCS#1（RSA PRIVATE KEY）或 PKCS#8（PRIVATE KEY）的 PEM。
func rsaPrivateKey(text string) *rsa.PrivateKey {
	block, _ := pem.Decode([]byte(text))
	var key *rsa.PrivateKey
	if block != nil {
		switch block.Type {
		case "RSA PRIVATE KEY":
			key, _ = x509.ParsePKCS1PrivateKey(block.Bytes)
		case "PRIVATE KEY":
			parsed, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
			key, _ = parsed.(*rsa.PrivateKey)
		}
	}
	if key == nil || key.N.BitLen() < minRSABits || key.N.BitLen() > maxRSABits {
		throwHost(hostRequestInvalid, "invalid RSA private key")
	}
	return key
}

// rsaPublicKey 接受 PKIX（PUBLIC KEY）或 PKCS#1（RSA PUBLIC KEY）的 PEM。
func rsaPublicKey(text string) *rsa.PublicKey {
	block, _ := pem.Decode([]byte(text))
	var key *rsa.PublicKey
	if block != nil {
		switch block.Type {
		case "PUBLIC KEY":
			parsed, _ := x509.ParsePKIXPublicKey(block.Bytes)
			key, _ = parsed.(*rsa.PublicKey)
		case "RSA PUBLIC KEY":
			key, _ = x509.ParsePKCS1PublicKey(block.Bytes)
		}
	}
	if key == nil || key.N.BitLen() < minRSABits || key.N.BitLen() > maxRSABits {
		throwHost(hostRequestInvalid, "invalid RSA public key")
	}
	return key
}
