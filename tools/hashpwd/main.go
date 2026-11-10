// 生成面板管理员密码哈希：sha256(salt:password)
// 用法: go run ./tools/hashpwd <salt> <password>
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Println("用法: hashpwd <salt> <password>")
		os.Exit(1)
	}
	h := sha256.Sum256([]byte(os.Args[1] + ":" + os.Args[2]))
	fmt.Println(hex.EncodeToString(h[:]))
}
