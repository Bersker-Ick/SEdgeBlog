package searchsubmit

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"time"
)

// joseHeader is fixed: Google Indexing only accepts RS256 service-account JWTs.
const joseHeader = `{"alg":"RS256","typ":"JWT"}`

type tokenClaims struct {
	Iss   string `json:"iss"`
	Scope string `json:"scope"`
	Aud   string `json:"aud"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

// SignJWT builds the assertion used for the service-account token exchange.
// The private key is parsed on every call: the token lives in memory only and
// nothing about the key is cached across releases.
func SignJWT(account *ServiceAccount, scope string, now time.Time) (string, error) {
	if account == nil || account.ClientEmail == "" {
		return "", errors.New("缺少 Google 服务账号")
	}
	key, err := parsePrivateKey(account.PrivateKey)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(tokenClaims{
		Iss:   account.ClientEmail,
		Scope: scope,
		Aud:   account.TokenURI,
		Iat:   now.Unix(),
		Exp:   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", err
	}
	signing := b64(joseHeader) + "." + b64(string(claims))
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("Google 服务账号私钥签名失败")
	}
	return signing + "." + b64(string(signature)), nil
}

func parsePrivateKey(raw string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.ReplaceAll(raw, `\n`, "\n")))
	if block == nil {
		return nil, errors.New("Google 服务账号私钥不是 PEM 格式")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
		return nil, errors.New("Google 服务账号私钥不是 RSA")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, errors.New("Google 服务账号私钥无法解析")
}

func b64(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}
