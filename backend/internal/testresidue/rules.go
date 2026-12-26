// Package testresidue 提供开发库集成测试残留的安全识别与清理逻辑。
//
// 设计口径（保守优先）：
//   - 只按“集成测试生成的资产码”显式白名单识别，不用“capture_ 前缀全是测试”这种假设；
//   - 资产码须命中白名单前缀，且默认还须以 _<数字> 结尾（uniqueAssetCode / uniqueCode 的产物），
//     避免误伤恰好以 it_ 开头的业务资产；
//   - capture_* 表还必须符合 15 §3.4 的治理列模板，且除 qc_scope 视图外没有其它依赖视图；
//   - 清理顺序：RLS 策略 → qc_scope 视图 → capture 父表（子分区随父表删除）→ 测试元数据；
//   - 关联测试资产以 data_assets.code 为权威来源；孤立 capture 表只在“测试前缀 + 规范结构”同时满足时
//     才纳入，其余一律保留并报告人工复核。
//
// 本包同时被 cmd/cleanup-test-residue 与 tests/integration 的 t.Cleanup hook 复用。
package testresidue

import (
	"fmt"
	"regexp"
	"strings"
)

// CaptureTablePrefix 是动态采集表的前缀（capture_{asset_code}，15 §3.4）。
const CaptureTablePrefix = "capture_"

// DefaultTestCodePrefixes 是仓库内集成测试生成资产码时使用过的全部前缀。
//
// 注意：这里是“按已知测试代码前缀”识别，不是“按 capture_ 表名”识别。
// 新增测试若换了前缀，请同步补充到本清单（或让测试统一使用 it_ 标记，推荐后者）。
var DefaultTestCodePrefixes = []string{
	"it_",              // uniqueAssetCode / uniqueTestAssetCode（新测试统一标记）
	"approval_asset_",  // qc_rule_approval_test.go（历史残留兼容；现已统一 it_ 前缀）
	"fill_asset_",      // 回填功能下线前的集成测试残留（fill 相关测试已移除）
	"job_asset_",       // background_job_test.go
	"qccfg_asset_",     // qc_config_test.go
	"qc_asset_",        // qc_engine_test.go
	"qc_no_contract_",  // qc_engine_test.go（仅模板绑定，无实际资产）
	"qc_scope_asset_",  // qc_engine_test.go
	"qc_unsafe_asset_", // qc_engine_test.go
	"qc_unsealed_",     // qc_engine_test.go
	"recheck_missing_", // qc_package_test.go（缺失资产用例）
	"async_asset_",     // qc_package_test.go
	"pkg_asset_",       // qc_package_test.go
	"pkg_missing_",     // qc_package_test.go
	"pkg_export_",      // qc_package_test.go
	"ver_asset_",       // qc_version_test.go
	"ver_asset2_",      // qc_version_test.go
}

// KnownCaptureSystemTables 是平台自身的固定表（不是 capture_{asset_code} 动态表）。
// 发现阶段直接跳过，避免把 capture_batches 等平台表误当成资产采集表。
var KnownCaptureSystemTables = map[string]struct{}{
	"capture_batches":                  {},
	"capture_batch_assets":             {},
	"capture_mapping_profile_versions": {},
	"capture_mapping_entries":          {},
	"capture_record_refs":              {},
}

// MatchOptions 控制测试资产码的识别规则。
type MatchOptions struct {
	// Prefixes 为允许的资产码前缀（含结尾下划线）；为空时使用 DefaultTestCodePrefixes。
	Prefixes []string
	// AllowAnySuffix 为 true 时不要求 _<数字> 结尾（用于人工复核后纳入不符合当前命名习惯的旧残留）。
	// 默认 false：只有像测试辅助函数那样以 _<数字> 结尾的资产码才会被自动识别。
	AllowAnySuffix bool
}

// DefaultMatchOptions 返回默认识别规则（内置测试前缀 + 要求数字后缀）。
func DefaultMatchOptions() MatchOptions {
	return MatchOptions{Prefixes: append([]string(nil), DefaultTestCodePrefixes...)}
}

func (o MatchOptions) withDefaults() MatchOptions {
	if len(o.Prefixes) == 0 {
		o.Prefixes = append([]string(nil), DefaultTestCodePrefixes...)
	}
	return o
}

// MatchAssetCode 判断资产码是否符合测试残留识别规则。
func (o MatchOptions) MatchAssetCode(code string) bool {
	o = o.withDefaults()
	for _, prefix := range o.Prefixes {
		if !strings.HasPrefix(code, prefix) || len(code) <= len(prefix) {
			continue
		}
		if o.AllowAnySuffix || hasNumericSuffix(code) {
			return true
		}
	}
	return false
}

// MatchCaptureTable 判断表名是否为“测试前缀 + 规范命名”的 capture_{code} 动态表，并返回资产码。
// 平台固定表（KnownCaptureSystemTables）永远返回 false。
func (o MatchOptions) MatchCaptureTable(table string) (string, bool) {
	if _, system := KnownCaptureSystemTables[table]; system {
		return "", false
	}
	if !strings.HasPrefix(table, CaptureTablePrefix) {
		return "", false
	}
	code := strings.TrimPrefix(table, CaptureTablePrefix)
	if !o.MatchAssetCode(code) {
		return "", false
	}
	return code, true
}

// hasNumericSuffix 判断字符串是否以 _<数字> 结尾。
//
// 测试辅助函数 uniqueAssetCode / uniqueCode 生成形如 <prefix>_<时间戳> 的资产码；
// 额外要求数字后缀可避免把 it_report、it_scope 这类无时间戳后缀的名称误判为测试资产。
func hasNumericSuffix(code string) bool {
	index := strings.LastIndexByte(code, '_')
	if index < 0 || index == len(code)-1 {
		return false
	}
	for _, r := range code[index+1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

var prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*_$`)

// NormalizePrefixes 校验并去重测试前缀，要求以小写字母开头、仅含小写字母/数字/下划线且以 _ 结尾。
// 这样前缀才能安全地用于资产码匹配，也避免把任意字符串当通配符。
func NormalizePrefixes(input []string) ([]string, error) {
	seen := make(map[string]struct{}, len(input))
	out := make([]string, 0, len(input))
	for _, raw := range input {
		prefix := strings.TrimSpace(raw)
		if prefix == "" {
			continue
		}
		if !prefixPattern.MatchString(prefix) {
			return nil, fmt.Errorf("测试前缀 %q 非法：须以小写字母开头、仅含小写字母/数字/下划线且以 _ 结尾", raw)
		}
		if _, exists := seen[prefix]; exists {
			continue
		}
		seen[prefix] = struct{}{}
		out = append(out, prefix)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("至少需要一个测试前缀")
	}
	return out, nil
}

// ParsePrefixList 解析逗号分隔的测试前缀列表（命令行 -prefix 使用）。
func ParsePrefixList(csv string) ([]string, error) {
	return NormalizePrefixes(strings.Split(csv, ","))
}
