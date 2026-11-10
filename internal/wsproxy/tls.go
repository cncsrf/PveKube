package wsproxy

import (
	"crypto/tls"
	"net"
)

// dialTLS 连接 PVE 节点（自签证书环境跳过校验）。
func dialTLS(host string) (net.Conn, error) {
	return tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true})
}
