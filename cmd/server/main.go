// PveKube（维立方 PVE 管理面板）后端入口。
// 轻量实现：仅标准库，配置文件 + PVE REST 代理 + 面板会话 + 审计日志。
package main

import (
	"flag"
	"log"
	"net/http"

	"pvekube/internal/api"
	"pvekube/internal/config"
	"pvekube/internal/pve"
	"pvekube/internal/store"
)

func main() {
	cfgPath := flag.String("config", "config.json", "配置文件路径")
	flag.Parse()

	cfg, err := config.LoadOrInit(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	auditStore, err := store.OpenAudit(cfg.DataDir)
	if err != nil {
		log.Fatalf("初始化审计存储失败: %v", err)
	}

	client := pve.NewClient(cfg.PVE)
	if err := client.Ping(); err != nil {
		log.Printf("警告: PVE 初始连接失败: %v（后台会自动重试）", err)
	} else {
		log.Printf("PVE 已连接: %s", cfg.PVE.URL)
	}

	srv := api.New(cfg, client, auditStore, *cfgPath)
	log.Printf("面板启动: http://0.0.0.0%s", cfg.Listen)
	log.Fatal(http.ListenAndServe(cfg.Listen, srv.Router()))
}
