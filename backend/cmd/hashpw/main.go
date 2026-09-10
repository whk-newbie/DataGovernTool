// Command hashpw 生成 bcrypt 口令哈希，供种子数据与运维重置口令使用。
//
// 用法：
//
//	go run ./cmd/hashpw -password 'Admin@12345'   # 输出一行哈希（可直接贴进 SQL）
//	go run ./cmd/hashpw                            # 交互式读取（不回显）
//
// 说明：哈希用于 users.password_hash（VARCHAR(255)），种子中的默认口令
// 必须在首次登录后修改（见 000008 迁移注释与 README 安全提示）。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/password"
)

func main() {
	plain := flag.String("password", "", "待哈希的明文口令（留空则从标准输入读取一行）")
	flag.Parse()

	value := *plain
	if value == "" {
		fmt.Fprint(os.Stderr, "请输入口令: ")
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取口令失败:", err)
			os.Exit(1)
		}
		value = strings.TrimRight(line, "\r\n")
	}

	hashed, err := password.Hash(value)
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成哈希失败:", err)
		os.Exit(1)
	}
	fmt.Println(hashed)
}
