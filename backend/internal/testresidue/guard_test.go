package testresidue

import "testing"

func validApplyOptions() ApplyOptions {
	return ApplyOptions{
		Apply:           true,
		ConfirmDatabase: "rpa_governance",
		Database:        "rpa_governance",
		Host:            "localhost",
		RoleBypassesRLS: true,
	}
}

func TestValidateApplyOptionsDryRunAlwaysAllowed(t *testing.T) {
	options := ApplyOptions{
		Apply:       false,
		Database:    "rpa_production",
		Host:        "db.example.com",
		Environment: "production",
	}
	if err := ValidateApplyOptions(options); err != nil {
		t.Fatalf("dry-run 不应被阻断: %v", err)
	}
}

func TestValidateApplyOptionsRequiresExplicitConfirmation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ApplyOptions)
	}{
		{"缺少确认库名", func(o *ApplyOptions) { o.ConfirmDatabase = "" }},
		{"确认库名仅空白", func(o *ApplyOptions) { o.ConfirmDatabase = "   " }},
		{"确认库名不一致", func(o *ApplyOptions) { o.ConfirmDatabase = "other_db" }},
		{"无法确定当前库", func(o *ApplyOptions) { o.Database = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := validApplyOptions()
			tc.mutate(&options)
			if err := ValidateApplyOptions(options); err == nil {
				t.Fatal("应拒绝不完整的 apply 确认")
			}
		})
	}
}

func TestValidateApplyOptionsAcceptsValidLocalApply(t *testing.T) {
	if err := ValidateApplyOptions(validApplyOptions()); err != nil {
		t.Fatalf("合法的本地开发库 apply 不应被拒绝: %v", err)
	}
}

func TestValidateApplyOptionsProductionGuards(t *testing.T) {
	t.Run("生产环境变量", func(t *testing.T) {
		options := validApplyOptions()
		options.Environment = "production"
		if err := ValidateApplyOptions(options); err == nil {
			t.Fatal("生产环境变量默认应拒绝")
		}
		options.AllowProduction = true
		if err := ValidateApplyOptions(options); err != nil {
			t.Fatalf("显式 allow-production 后应放行: %v", err)
		}
	})
	t.Run("生产风格库名", func(t *testing.T) {
		options := validApplyOptions()
		options.Database = "rpa_governance_prod"
		options.ConfirmDatabase = options.Database
		if err := ValidateApplyOptions(options); err == nil {
			t.Fatal("库名含 prod 默认应拒绝")
		}
		options.AllowProduction = true
		if err := ValidateApplyOptions(options); err != nil {
			t.Fatalf("显式 allow-production 后应放行: %v", err)
		}
	})
	t.Run("非生产环境变量不阻断", func(t *testing.T) {
		options := validApplyOptions()
		options.Environment = "development"
		if err := ValidateApplyOptions(options); err != nil {
			t.Fatalf("development 环境不应阻断: %v", err)
		}
	})
}

func TestValidateApplyOptionsHostGuards(t *testing.T) {
	localHosts := []string{"localhost", "127.0.0.1", "::1", "[::1]", "", "/var/run/postgresql", "/tmp"}
	for _, host := range localHosts {
		options := validApplyOptions()
		options.Host = host
		if err := ValidateApplyOptions(options); err != nil {
			t.Errorf("本机 host %q 不应被拒绝: %v", host, err)
		}
	}
	for _, host := range []string{"db.example.com", "postgres", "10.0.0.5", "192.168.1.10"} {
		options := validApplyOptions()
		options.Host = host
		if err := ValidateApplyOptions(options); err == nil {
			t.Errorf("远程 host %q 默认应拒绝", host)
		}
		options.AllowNonLocal = true
		if err := ValidateApplyOptions(options); err != nil {
			t.Errorf("显式 allow-non-local 后 host %q 应放行: %v", host, err)
		}
	}
}

func TestValidateApplyOptionsRequiresRLSBypass(t *testing.T) {
	options := validApplyOptions()
	options.RoleBypassesRLS = false
	if err := ValidateApplyOptions(options); err == nil {
		t.Fatal("无超级用户/BYPASSRLS 角色不应允许 apply")
	}
}

func TestValidateApplyOptionsRejectsProductionLikeEnvironmentNames(t *testing.T) {
	for _, env := range []string{"prod", "production", "prod-eu", "prod_west", "production-us", "prd", "live", "release"} {
		options := validApplyOptions()
		options.Environment = env
		if err := ValidateApplyOptions(options); err == nil {
			t.Errorf("环境 %q 应被判定为生产并拒绝", env)
		}
	}
	for _, env := range []string{"dev", "development", "local", "staging", "test", "nonprod"} {
		options := validApplyOptions()
		options.Environment = env
		if err := ValidateApplyOptions(options); err != nil {
			t.Errorf("环境 %q 不应被判定为生产: %v", env, err)
		}
	}
}
