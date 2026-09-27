// Package config 的环境变量覆盖能力。
//
// 容器化部署（24 §十一 Docker 部署）要求同一镜像可在不同环境运行，
// 因此支持用环境变量覆盖配置文件中的任意叶子字段，规则如下：
//
//	前缀 DGP_ + 字段路径（以 _ 连接，全大写）
//	server.port            → DGP_SERVER_PORT=9090
//	database.dsn           → DGP_DATABASE_DSN=postgres://...
//	auth.jwt.secret_ref    → DGP_AUTH_JWT_SECRET_REF=file:///run/secrets/jwt
//
// 另外支持 *_FILE 间接寻址，用于 Docker/K8s secret 挂载：
//
//	DGP_DATABASE_DSN_FILE=/run/secrets/pg_dsn
//
// 优先级：环境变量 > 配置文件 > 内置缺省值。
package config

import (
	"fmt"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// EnvPrefix 是所有覆盖变量的统一前缀。
const EnvPrefix = "DGP_"

// applyEnv 用环境变量覆盖配置中的叶子字段。
func applyEnv(cfg *Config) error {
	return bindEnv(reflect.ValueOf(cfg).Elem(), EnvPrefix)
}

// bindEnv 递归遍历结构体，对每个可设置的叶子字段尝试读取环境变量。
func bindEnv(value reflect.Value, prefix string) error {
	typ := value.Type()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		// 嵌套结构体（不含时间等基础类型的结构体）继续下钻。
		fieldValue := value.Field(i)
		if fieldValue.Kind() == reflect.Struct && field.Type != reflect.TypeOf(time.Duration(0)) {
			if err := bindEnv(fieldValue, prefix+envKey(field.Name)+"_"); err != nil {
				return err
			}
			continue
		}

		name := prefix + envKey(field.Name)
		raw, ok, err := lookupEnv(name)
		if err != nil {
			return err
		}
		if !ok {
			// 兼容旧拼写（如 DGP_AUTH_AGENT_MTLSENABLED）：既保证既有部署不失效，
			// 也让文档只宣传规范拼写。新旧同时存在时以新拼写为准。
			if legacy := prefix + legacyEnvKey(field.Name); legacy != name {
				raw, ok, err = lookupEnv(legacy)
				if err != nil {
					return err
				}
			}
		}
		if !ok {
			continue
		}
		if err := assign(fieldValue, raw, name); err != nil {
			return err
		}
	}
	return nil
}

// envKey 把 Go 字段名转换为环境变量片段，遵循 CamelCase → CAMEL_CASE：
//
//	MaxOpenConns   → MAX_OPEN_CONNS   （小写→大写边界插下划线）
//	DSN / JWT / SSE → DSN / JWT / SSE （整段缩写不拆）
//	CPUWarn        → CPU_WARN         （缩写后重新开始单词：在最后一个大写字母前插下划线）
//	MTLSEnabled    → MTLS_ENABLED
//
// 第三条规则是**修正**（实现期补正）：旧实现只在下一位是小写时回看，`CPUWarn` 会被拼成 `CPUWARN`、
// `MTLSEnabled` 拼成 `MTLSENABLED`——运维按直觉写 `DGP_ALERTS_CPU_WARN` 不会报错，只会**静默失效**。
// 为不破坏既有部署，`bindEnv` 仍接受旧拼写（见 legacyEnvKey），新拼写为文档口径。
func envKey(name string) string {
	runes := []rune(name)
	var b strings.Builder
	for i, r := range runes {
		if i > 0 && r >= 'A' && r <= 'Z' {
			prev := runes[i-1]
			nextIsLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			startsNewWord := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') ||
				(prev >= 'A' && prev <= 'Z' && nextIsLower)
			if startsNewWord {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}

// legacyEnvKey 是修正前的拼写规则（仅小写/数字之后插下划线），只用于兼容既有部署的旧变量名。
func legacyEnvKey(name string) string {
	var b strings.Builder
	var prev rune
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' && (prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9') {
			b.WriteByte('_')
		}
		b.WriteRune(r)
		prev = r
	}
	return strings.ToUpper(b.String())
}

// lookupEnv 读取变量，支持 NAME_FILE 间接读取（Docker secret 挂载）。
func lookupEnv(name string) (string, bool, error) {
	if path, ok := os.LookupEnv(name + "_FILE"); ok && strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(path))
		if err != nil {
			return "", false, fmt.Errorf("读取环境变量 %s_FILE 指向的密钥文件失败: %w", name, err)
		}
		return strings.TrimRight(string(raw), "\r\n"), true, nil
	}
	raw, ok := os.LookupEnv(name)
	if !ok {
		return "", false, nil
	}
	return raw, true, nil
}

// assign 按字段类型解析并写入值。
func assign(field reflect.Value, raw, name string) error {
	switch field.Kind() {
	case reflect.String:
		field.SetString(raw)
	case reflect.Bool:
		parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("环境变量 %s 不是合法布尔值 %q", name, raw)
		}
		field.SetBool(parsed)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		// time.Duration 以 Go duration 字符串书写，便于与配置文件保持一致。
		if field.Type() == reflect.TypeOf(time.Duration(0)) {
			parsed, err := time.ParseDuration(strings.TrimSpace(raw))
			if err != nil {
				return fmt.Errorf("环境变量 %s 不是合法时长 %q（如 5m、30s）", name, raw)
			}
			field.SetInt(int64(parsed))
			break
		}
		parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return fmt.Errorf("环境变量 %s 不是合法整数 %q", name, raw)
		}
		field.SetInt(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil {
			return fmt.Errorf("环境变量 %s 不是合法浮点数 %q", name, raw)
		}
		field.SetFloat(parsed)
	case reflect.Map:
		// 仅支持 map[string]int（如 compliance.retention_days），格式 k=v,k=v。
		if field.Type() != reflect.TypeOf(map[string]int{}) {
			return nil
		}
		parsed, err := parseStringIntMap(raw)
		if err != nil {
			return fmt.Errorf("环境变量 %s 格式错误: %w", name, err)
		}
		field.Set(reflect.ValueOf(parsed))
	default:
		return fmt.Errorf("环境变量 %s 对应的字段类型 %s 暂不支持覆盖", name, field.Kind())
	}
	return nil
}

// parseStringIntMap 解析 k=v,k=v 形式的映射。
func parseStringIntMap(raw string) (map[string]int, error) {
	result := map[string]int{}
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("片段 %q 缺少 =", pair)
		}
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("片段 %q 的值不是整数", pair)
		}
		result[strings.TrimSpace(key)] = parsed
	}
	return result, nil
}

// EnvNames 返回所有可被环境变量覆盖的配置项名（含 DGP_ 前缀，不含 *_FILE 变体）。
//
// 用途：部署编排（K8s manifests / compose）里出现的每个 DGP_* 变量都必须能在本集合中找到，
// 否则就是拼错的变量名——它不会报错，只会**静默失效**（用默认值跑生产）。
// 该检查由 tools/k8scheck 在 CI/本地执行（见 scripts/check-k8s.sh）。
func EnvNames() []string {
	names := make([]string, 0, 64)
	collectEnvNames(reflect.ValueOf(Config{}), EnvPrefix, &names)
	sort.Strings(names)
	return names
}

// collectEnvNames 递归收集叶子字段的环境变量名（与 bindEnv 的遍历规则保持一致）。
func collectEnvNames(value reflect.Value, prefix string, names *[]string) {
	typ := value.Type()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		if field.Type.Kind() == reflect.Struct && field.Type != reflect.TypeOf(time.Duration(0)) {
			collectEnvNames(value.Field(i), prefix+envKey(field.Name)+"_", names)
			continue
		}
		*names = append(*names, prefix+envKey(field.Name))
	}
}
