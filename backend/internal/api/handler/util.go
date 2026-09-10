package handler

import "strconv"

// parseInt64 解析十进制正整数（供路径参数使用）。
func parseInt64(raw string) (int64, error) {
	return strconv.ParseInt(raw, 10, 64)
}
