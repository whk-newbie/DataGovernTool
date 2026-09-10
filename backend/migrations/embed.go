// Package migrations 内嵌全部 SQL 迁移脚本，供 cmd/migrate 使用。
//
// 编号与内容登记见《29-table-inventory-migrations.md》；
// 命名规范：0000NN_<snake_case_desc>.up.sql / .down.sql（forward-only）。
package migrations

import "embed"

// FS 是内嵌的迁移脚本集合（iofs 源直接读取当前目录下的 *.sql）。
//
//go:embed *.sql
var FS embed.FS
