// Command migrate 执行数据库迁移（forward-only，见 29-table-inventory-migrations.md）。
//
// 用法：
//
//	go run ./cmd/migrate -config configs/config.yaml up        # 应用全部迁移
//	go run ./cmd/migrate -config configs/config.yaml down 1    # 回滚一步（仅本地开发）
//	go run ./cmd/migrate -config configs/config.yaml version   # 查看当前版本
//	go run ./cmd/migrate -dsn "postgres://..." up              # 直接指定 DSN（CI 用）
//
// 说明：生产遵循 forward-only，破坏性变更通过"补偿迁移"处理（30-development-plan.md §3.3）。
package main

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib" // 注册 database/sql 的 pgx 驱动

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/migrations"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "迁移失败:", err)
		os.Exit(1)
	}
}

// run 解析参数并执行迁移动作。
func run() error {
	configPath := flag.String("config", "", "配置文件路径（与 -dsn 二选一）")
	dsn := flag.String("dsn", "", "PostgreSQL DSN（优先于 -config）")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		return errors.New("缺少动作参数：up | down [n] | version")
	}
	action := args[0]

	resolvedDSN, err := resolveDSN(*configPath, *dsn)
	if err != nil {
		return err
	}

	migrator, closeFn, err := newMigrator(resolvedDSN)
	if err != nil {
		return err
	}
	defer closeFn()

	switch action {
	case "up":
		if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return err
		}
		return reportVersion(migrator, "迁移已应用")
	case "down":
		steps := 1
		if len(args) > 1 {
			if _, err := fmt.Sscanf(args[1], "%d", &steps); err != nil {
				return fmt.Errorf("回滚步数不合法: %s", args[1])
			}
		}
		if err := migrator.Steps(-steps); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return err
		}
		return reportVersion(migrator, fmt.Sprintf("已回滚 %d 步", steps))
	case "version":
		return reportVersion(migrator, "当前版本")
	default:
		return fmt.Errorf("未知动作: %s（支持 up | down [n] | version）", action)
	}
}

// resolveDSN 依次从 -dsn、-config 解析数据库连接串。
func resolveDSN(configPath, dsn string) (string, error) {
	if dsn != "" {
		return dsn, nil
	}
	if configPath == "" {
		return "", errors.New("必须提供 -dsn 或 -config")
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return "", err
	}
	return cfg.Database.DSN, nil
}

// newMigrator 构建 golang-migrate 实例（内嵌 iofs 源 + pgx5 驱动）。
func newMigrator(dsn string) (*migrate.Migrate, func(), error) {
	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("加载内嵌迁移脚本失败: %w", err)
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("打开迁移数据库连接失败: %w", err)
	}

	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{})
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("初始化迁移驱动失败: %w", err)
	}

	migrator, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("初始化迁移器失败: %w", err)
	}

	return migrator, func() { _ = db.Close() }, nil
}

// reportVersion 输出当前迁移版本与脏标记。
func reportVersion(migrator *migrate.Migrate, prefix string) error {
	version, dirty, err := migrator.Version()
	if err != nil {
		if errors.Is(err, migrate.ErrNilVersion) {
			fmt.Printf("%s: 尚无已应用迁移\n", prefix)
			return nil
		}
		return err
	}
	fmt.Printf("%s: version=%d dirty=%v\n", prefix, version, dirty)
	return nil
}
