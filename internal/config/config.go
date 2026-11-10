// Package config 面板配置：监听地址、面板账号、PVE 实例连接信息。
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

type PVEInstance struct {
	URL         string `json:"url"`         // 如 https://10.0.0.10:8006
	User        string `json:"user"`        // 如 root@pam
	Password    string `json:"password"`    // 密码登录（与 Token 二选一，密码用于自动换取 ticket）
	TokenID     string `json:"tokenId"`     // 可选：如 root@pam!panel
	TokenSecret string `json:"tokenSecret"` // 可选
	InsecureTLS bool   `json:"insecureTLS"` // PVE 默认自签证书，自用环境通常为 true
	Name        string `json:"name"`        // 实例显示名
}

type Config struct {
	Listen  string       `json:"listen"`  // 如 :8080
	DataDir string       `json:"dataDir"` // 审计日志等数据目录
	Admin   AdminAccount `json:"admin"`
	PVE     PVEInstance  `json:"pve"`
}

type AdminAccount struct {
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"` // sha256_hex(salt:password)，由 tools/hashpwd 生成
	Salt         string `json:"salt"`
}

// Load 读取配置文件。字段缺失时提供可用默认值，方便快速启动。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.Admin.Username == "" {
		c.Admin.Username = "admin"
	}
	if c.PVE.Name == "" {
		c.PVE.Name = "PVE 主机"
	}
	if c.PVE.User == "" {
		c.PVE.User = "root@pam"
	}
	return &c, nil
}

// Save 把配置写回文件（含明文 PVE 密码，因此权限固定 0600）。
func Save(path string, c *Config) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0600)
}

// LoadOrInit 读取配置；文件不存在时按环境变量现场生成一份并落盘——给 Docker 用，
// 省掉"先手写 config.json 再启动"这一步（首次 `docker run` 带上 -e PVE_URL/-e PVE_PASSWORD 即可）。
// 只要文件已在，就一律以文件为准，不读环境变量。
func LoadOrInit(path string) (*Config, error) {
	c, err := Load(path)
	if err == nil {
		return c, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if strings.TrimSpace(os.Getenv("PVE_URL")) == "" {
		return nil, fmt.Errorf("未找到配置文件 %s，也没有设置 PVE_URL 环境变量。\n"+
			"  · 一键脚本安装：执行 deploy.sh，会自动生成\n"+
			"  · Docker 安装：docker run ... -e PVE_URL=https://<PVE地址>:8006 -e PVE_PASSWORD=<PVE密码>，首次启动自动生成\n"+
			"  · 手工安装：cp config.example.json %s 后改内容", path, path)
	}

	c, err = fromEnv(path)
	if err != nil {
		return nil, err
	}
	if err := Save(path, c); err != nil {
		return nil, fmt.Errorf("生成 %s 失败: %w", path, err)
	}
	log.Printf("已按环境变量生成配置文件: %s", path)
	return c, nil
}

// defaultPanelPassword 是首次启动（按环境变量生成配置）时面板账号的默认密码，
// 目的是少让用户填一项；登录后到「系统设置 → 账号安全」改掉即可。
const defaultPanelPassword = "admin888"

// fromEnv 用环境变量拼出配置。只认 Docker 部署最常填的那几个：
// PVE_URL / PVE_USER / PVE_PASSWORD（或 PVE_TOKEN_ID + PVE_TOKEN_SECRET）/ PVE_INSECURE / PVE_NAME，
// PANEL_USER / PANEL_PASSWORD，LISTEN / DATA_DIR。
func fromEnv(cfgPath string) (*Config, error) {
	env := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	dataDir := env("DATA_DIR", filepath.Dir(cfgPath))
	if dataDir == "." || dataDir == "" {
		dataDir = "./data"
	}

	pveURL := strings.TrimRight(env("PVE_URL", ""), "/")
	if !strings.HasPrefix(pveURL, "http://") && !strings.HasPrefix(pveURL, "https://") {
		return nil, fmt.Errorf("PVE_URL 需要带协议，例如 https://192.168.1.10:8006（当前是 %q）", pveURL)
	}

	pve := PVEInstance{
		URL:         pveURL,
		User:        env("PVE_USER", "root@pam"),
		Password:    os.Getenv("PVE_PASSWORD"),
		TokenID:     strings.TrimSpace(os.Getenv("PVE_TOKEN_ID")),
		TokenSecret: strings.TrimSpace(os.Getenv("PVE_TOKEN_SECRET")),
		InsecureTLS: envBool("PVE_INSECURE", true),
		Name:        env("PVE_NAME", "PVE 主机"),
	}
	if pve.TokenID != "" {
		if pve.TokenSecret == "" {
			return nil, errors.New("设置了 PVE_TOKEN_ID 就必须同时设置 PVE_TOKEN_SECRET")
		}
		pve.Password = "" // 用 Token 时不再保留密码
	} else if pve.Password == "" {
		return nil, errors.New("缺少 PVE 凭据：请设置 PVE_PASSWORD，或 PVE_TOKEN_ID + PVE_TOKEN_SECRET")
	}

	salt := randomHex(8)
	pw := os.Getenv("PANEL_PASSWORD")
	if pw == "" {
		pw = defaultPanelPassword // 少让用户填一项，登录后到「账号安全」改成自己的
		log.Printf("未指定 PANEL_PASSWORD，面板密码使用默认值 %s，请登录后及时修改", defaultPanelPassword)
	}

	return &Config{
		Listen:  env("LISTEN", ":8080"),
		DataDir: dataDir,
		Admin: AdminAccount{
			Username:     env("PANEL_USER", "admin"),
			Salt:         salt,
			PasswordHash: hashPassword(salt, pw),
		},
		PVE: pve,
	}, nil
}

// envBool 解析布尔型环境变量：1/true/yes/on 为真，0/false/no/off 为假，其它取默认值。
func envBool(key string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

// hashPassword 与 api 包保持一致：sha256_hex(salt:password)。
func hashPassword(salt, password string) string {
	h := sha256.Sum256([]byte(salt + ":" + password))
	return hex.EncodeToString(h[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", os.Getpid()) // 极端情况下退回进程号，不至于没有盐
	}
	return hex.EncodeToString(b)
}
