package plugin

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"

	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
)

// VisitorHeader 是前台调用插件接口时携带访客标识的请求头。加载脚本把签发的令牌存在 localStorage，每次请求带上。
const VisitorHeader = "X-Zcard-Visitor"

// visitorAAD 把令牌绑定到“插件访客标识”这一用途：同一把数据密钥加密的其他密文（插件设置、凭据列）不能冒充。
var visitorAAD = []byte("zcard-plugin-visitor-v1")

// maxVisitorTokenLen 是令牌的长度上限（正常为 59 个字符：12 字节 nonce + 16 字节 ID + 16 字节标签，base64url）。
const maxVisitorTokenLen = 128

// issueVisitor 签发一个匿名访客标识：随机 16 字节 ID 用实例数据密钥（ZCARD_DATA_KEY）加密认证，令牌不透明、插件无法伪造。
// 未配置数据密钥的开发环境每次重启换一把临时密钥，之前签发的令牌随之失效（前台重新签发即可）。
func issueVisitor(box *crypto.Box) (token, id string, err error) {
	raw := make([]byte, 16)
	if _, err = rand.Read(raw); err != nil {
		return "", "", err
	}
	sealed, err := box.Seal(raw, visitorAAD)
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), hex.EncodeToString(raw), nil
}

// openVisitor 校验令牌并取出访客 ID；被篡改、伪造或格式不对时 ok 为 false。
func openVisitor(box *crypto.Box, token string) (id string, ok bool) {
	if token == "" || len(token) > maxVisitorTokenLen {
		return "", false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", false
	}
	raw, err := box.Open(sealed, visitorAAD)
	if err != nil || len(raw) != 16 {
		return "", false
	}
	return hex.EncodeToString(raw), true
}
