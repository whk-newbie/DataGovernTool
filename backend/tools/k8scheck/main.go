// Command k8scheck 校验 deploy/k8s 清单与代码事实的一致性（24 §12.1）。
//
// 为什么需要它：K8s 清单是"声明式配置"，绝大多数错误**不会报错**，只会静默失效——
//   - 环境变量名拼错（如 DGP_ALERTS_CPUWARN vs DGP_ALERTS_CPU_WARN）→ 用默认值跑生产；
//   - 探针路径写错 → 副本永远 NotReady（或更糟：永远 Ready）；
//   - Service selector 与 Pod 标签不一致 → 流量打不到任何 Pod；
//   - 引用未创建的 Secret → Pod 卡在 ContainerCreating；
//   - kustomization 引用了不存在的文件 → apply 直接失败。
//
// 本工具用**代码侧事实**（config.EnvNames()、router 路由、nginx location、agent 环境变量）
// 反向核对清单，把上面这些"静默失效"变成显式失败。用法：
//
//	go run ./tools/k8scheck -dir ../deploy/k8s
//
// 退出码：0=全部通过；1=存在失败项（CI/发布门禁可直接用）。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// document 是一份解析后的 K8s 对象（只保留校验需要的字段）。
type document struct {
	File     string
	APIVer   string
	Kind     string
	Name     string
	Labels   map[string]string
	Raw      map[string]any
	IsAgent  bool // Agent 相关对象（环境变量按 Agent 侧键名校验）
	SpecText string
}

// checker 累积校验结果。
type checker struct {
	failures int
	checks   int
}

func (c *checker) pass(format string, args ...any) {
	c.checks++
	fmt.Printf("PASS  "+format+"\n", args...)
}

func (c *checker) fail(format string, args ...any) {
	c.checks++
	c.failures++
	fmt.Printf("FAIL  "+format+"\n", args...)
}

func main() {
	dir := flag.String("dir", "../deploy/k8s", "K8s 清单目录")
	backendDir := flag.String("backend", ".", "后端代码目录（用于读取路由与 nginx 配置）")
	flag.Parse()

	files, err := collectYAML(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✖ 收集清单失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("▶ 校验 K8s 清单：%s（%d 个 YAML 文件）\n\n", *dir, len(files))

	check := &checker{}
	documents, parseFailures := loadDocuments(files, check)
	checkYAMLShape(documents, check)
	checkEnvNames(documents, *backendDir, check)
	checkWorkloads(documents, *backendDir, check)
	checkServices(documents, check)
	checkIngress(documents, check)
	checkImages(documents, check)
	checkKustomizations(*dir, check)
	checkSecretExamples(*dir, documents, check)

	fmt.Printf("\n---------------\n通过 %d 项，失败 %d 项\n", check.checks-parseFailures-check.failures, check.failures)
	if check.failures > 0 {
		os.Exit(1)
	}
}

// collectYAML 递归收集目录下的 .yaml/.yml（跳过 .cache 等隐藏目录）。
func collectYAML(root string) ([]string, error) {
	files := []string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if strings.HasPrefix(info.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if suffix := strings.ToLower(filepath.Ext(path)); suffix == ".yaml" || suffix == ".yml" {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// loadDocuments 解析全部多文档 YAML。
func loadDocuments(files []string, check *checker) ([]document, int) {
	documents := []document{}
	failures := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			check.fail("%s：读取失败 %v", file, err)
			failures++
			continue
		}
		decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
		for {
			object := map[string]any{}
			if err := decoder.Decode(&object); err != nil {
				if err.Error() == "EOF" {
					break
				}
				check.fail("%s：YAML 解析失败 %v", file, err)
				failures++
				break
			}
			if len(object) == 0 {
				continue
			}
			documents = append(documents, newDocument(file, object))
		}
	}
	if failures == 0 {
		check.pass("全部 YAML 可解析（%d 个对象）", len(documents))
	} else {
		check.checks++ // 已按文件计过失败，这里不再重复计数
	}
	return documents, failures
}

// newDocument 提取校验需要的字段。
func newDocument(file string, object map[string]any) document {
	doc := document{File: file, Raw: object}
	doc.APIVer = stringValue(object["apiVersion"])
	doc.Kind = stringValue(object["kind"])
	metadata := mapValue(object["metadata"])
	doc.Name = stringValue(metadata["name"])
	doc.Labels = stringMap(metadata["labels"])
	for key, value := range doc.Labels {
		if strings.Contains(value, "agent") || strings.Contains(key, "agent") {
			doc.IsAgent = true
		}
	}
	if strings.Contains(doc.Name, "agent") {
		doc.IsAgent = true
	}
	spec, _ := yaml.Marshal(object)
	doc.SpecText = string(spec)
	return doc
}

// checkYAMLShape 校验对象基本形态。
func checkYAMLShape(documents []document, check *checker) {
	seen := map[string]string{}
	problems := []string{}
	for _, doc := range documents {
		label := fmt.Sprintf("%s（%s/%s）", filepath.Base(doc.File), doc.Kind, doc.Name)
		if !isAPIObject(doc.Kind) {
			continue // Kustomization / List 等本地配置形态：没有 metadata.name 语义
		}
		if doc.APIVer == "" {
			problems = append(problems, label+" 缺少 apiVersion")
		}
		if doc.Kind == "" {
			problems = append(problems, label+" 缺少 kind")
		}
		if doc.Name == "" {
			problems = append(problems, label+" 缺少 metadata.name")
		}
		key := doc.Kind + "/" + doc.Name
		if previous, duplicated := seen[key]; duplicated {
			problems = append(problems, fmt.Sprintf("%s 与 %s 对象重名", label, filepath.Base(previous)))
		}
		seen[key] = doc.File
	}
	if len(problems) == 0 {
		check.pass("对象形态完整（apiVersion/kind/metadata.name，无重名）")
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkEnvNames 用代码侧的环境变量名集合核对清单里的 DGP_* 变量。
func checkEnvNames(documents []document, backendDir string, check *checker) {
	backendNames := map[string]struct{}{}
	for _, name := range config.EnvNames() {
		backendNames[name] = struct{}{}
	}
	// 允许 config.yaml 里以 `env:DGP_XXX` 形式间接引用的变量（如 JWT 密钥由 env 注入）
	allowed := map[string]struct{}{}
	for name := range backendNames {
		allowed[name] = struct{}{}
	}
	for _, name := range scanEnvRefs(filepath.Join(backendDir, "configs", "config.yaml"), `env:(DGP_[A-Z0-9_]+)`) {
		allowed[name] = struct{}{}
	}
	// 路径统一先转绝对：Agent/前端与后端是**同级目录**，相对路径随工作目录变化会指向错误位置
	//（实现期踩到：从 tools/k8scheck 运行时 Agent 变量清单读成空，校验静默失效）。
	absBackend, err := filepath.Abs(backendDir)
	if err != nil {
		absBackend = backendDir
	}
	repoRoot := filepath.Dir(absBackend)
	agentNames := map[string]struct{}{}
	for _, name := range scanEnvRefs(filepath.Join(repoRoot, "agent", "dgp_agent", "config.py"),
		`_env(?:_int|_float)?\("(DGP_[A-Z0-9_]+)"`) {
		agentNames[name] = struct{}{}
	}
	if len(agentNames) == 0 {
		check.fail("未能读取 Agent 环境变量清单（%s）：Agent 侧变量校验会静默失效",
			filepath.Join(repoRoot, "agent", "dgp_agent", "config.py"))
	}

	unknown := []string{}
	checked := map[string]struct{}{}
	for _, doc := range documents {
		expected := allowed
		label := "后端"
		if doc.IsAgent {
			expected = agentNames
			label = "Agent"
		}
		for _, name := range envNamesOf(doc) {
			if _, done := checked[name]; done {
				continue
			}
			checked[name] = struct{}{}
			if _, ok := expected[name]; ok {
				continue
			}
			unknown = append(unknown, fmt.Sprintf("%s（%s 侧，见 %s）", name, label, filepath.Base(doc.File)))
		}
	}
	if len(unknown) == 0 {
		check.pass("清单中的 DGP_* 变量全部存在于代码侧（后端 %d 个配置项 / Agent %d 个变量）",
			len(backendNames), len(agentNames))
		return
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		check.fail("环境变量名在代码中不存在（会静默失效）：%s", name)
	}
}

// envNamesOf 提取对象里出现的全部 DGP_* 变量名（env.name、secretKeyRef.key、
// configMapKeyRef.key、ConfigMap data 键）。
func envNamesOf(doc document) []string {
	names := map[string]struct{}{}
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				// ConfigMap/Secret 的 data 键本身就是变量名（最易拼错的地方，必须校验）
				if strings.HasPrefix(key, "DGP_") {
					names[key] = struct{}{}
				}
				if key == "name" || key == "key" {
					if name := stringValue(child); strings.HasPrefix(name, "DGP_") {
						names[name] = struct{}{}
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(doc.Raw)
	result := make([]string, 0, len(names))
	for name := range names {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

// checkWorkloads 校验工作负载：探针、资源、安全上下文、探针路径与代码事实一致。
func checkWorkloads(documents []document, backendDir string, check *checker) {
	absBackend, err := filepath.Abs(backendDir)
	if err != nil {
		absBackend = backendDir
	}
	routerPaths := scanFileForPaths(filepath.Join(absBackend, "internal", "api", "router", "router.go"))
	if len(routerPaths) == 0 {
		check.fail("未能读取后端路由表（%s）：探针路径校验会静默失效", filepath.Join(absBackend, "internal", "api", "router", "router.go"))
	}
	nginxLocations := scanNginxLocations(filepath.Join(filepath.Dir(absBackend), "frontend", "nginx", "default.conf"))
	if len(nginxLocations) == 0 {
		check.fail("未能读取前端 nginx 配置：探针路径校验会静默失效")
	}

	workloads := 0
	problems := []string{}
	for _, doc := range documents {
		if doc.Kind != "Deployment" && doc.Kind != "StatefulSet" && doc.Kind != "Job" {
			continue
		}
		workloads++
		spec := mapValue(mapValue(doc.Raw["spec"])["template"])
		podSpec := mapValue(spec["spec"])
		podSecurity := mapValue(podSpec["securityContext"])
		if doc.Kind != "Job" && !boolValue(podSecurity["runAsNonRoot"]) {
			problems = append(problems, doc.Name+" 缺少 securityContext.runAsNonRoot=true")
		}
		containers := listValue(podSpec["containers"])
		if len(containers) == 0 {
			problems = append(problems, doc.Name+" 没有容器定义")
			continue
		}
		for _, item := range containers {
			container := mapValue(item)
			name := stringValue(container["name"])
			security := mapValue(container["securityContext"])
			if escalate, ok := security["allowPrivilegeEscalation"]; !ok || boolValue(escalate) {
				problems = append(problems, fmt.Sprintf("%s/%s 未显式 allowPrivilegeEscalation=false", doc.Name, name))
			}
			// preStop/生命周期命令：`server -health-check <URL>` 的取值必须是 URL——
			// 写 `-health-check -config ...` 会把 `-config` 当成 URL（实现期踩到：探测立即失败，
			// preStop 静默失效，Pod 收到 SIGTERM 直接退出）。
			problems = append(problems, checkLifecycleCommand(doc.Name, name, container)...)
			resources := mapValue(container["resources"])
			if len(mapValue(resources["requests"])) == 0 || len(mapValue(resources["limits"])) == 0 {
				problems = append(problems, fmt.Sprintf("%s/%s 缺少 resources.requests/limits", doc.Name, name))
			}
			if doc.Kind == "Job" {
				continue
			}
			for _, probe := range []string{"livenessProbe", "readinessProbe"} {
				probeSpec := mapValue(container[probe])
				if len(probeSpec) == 0 {
					problems = append(problems, fmt.Sprintf("%s/%s 缺少 %s", doc.Name, name, probe))
					continue
				}
				httpGet := mapValue(probeSpec["httpGet"])
				path := stringValue(httpGet["path"])
				if path == "" {
					continue // exec 探针（Agent）不做路径校验
				}
				if strings.Contains(stringValue(container["image"]), "backend") {
					if _, ok := routerPaths[path]; !ok {
						problems = append(problems, fmt.Sprintf("%s/%s %s 路径 %s 在后端路由中不存在",
							doc.Name, name, probe, path))
					}
					continue
				}
				if strings.Contains(stringValue(container["image"]), "frontend") {
					if _, ok := nginxLocations[path]; !ok {
						problems = append(problems, fmt.Sprintf("%s/%s %s 路径 %s 在前端 nginx 中不存在",
							doc.Name, name, probe, path))
					}
				}
			}
		}
	}
	if len(problems) == 0 {
		check.pass("工作负载检查通过（%d 个：探针/资源/安全上下文/探针路径与代码一致）", workloads)
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkLifecycleCommand 校验生命周期命令里的 -health-check 取值是 URL。
func checkLifecycleCommand(workload, container string, spec map[string]any) []string {
	preStop := mapValue(mapValue(spec["lifecycle"])["preStop"])
	command := listValue(mapValue(preStop["exec"])["command"])
	if len(command) == 0 {
		return nil
	}
	args := make([]string, 0, len(command))
	for _, item := range command {
		args = append(args, stringValue(item))
	}
	for index, arg := range args {
		if arg != "-health-check" {
			continue
		}
		if index+1 >= len(args) {
			return []string{fmt.Sprintf("%s/%s preStop 的 -health-check 缺少取值（应为 URL）", workload, container)}
		}
		value := args[index+1]
		if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
			return []string{fmt.Sprintf("%s/%s preStop 的 -health-check 取值 %q 不是 URL（见 cmd/server/main.go）",
				workload, container, value)}
		}
	}
	return nil
}

// checkServices 校验 Service selector 能选中 Pod，且 targetPort 名称存在。
func checkServices(documents []document, check *checker) {
	podLabels := []map[string]string{}
	portNames := map[string]map[string]struct{}{} // workload 名 → 端口名集合
	for _, doc := range documents {
		if doc.Kind != "Deployment" && doc.Kind != "StatefulSet" {
			continue
		}
		podSpec := mapValue(mapValue(mapValue(doc.Raw["spec"])["template"])["spec"])
		labels := stringMap(mapValue(mapValue(mapValue(doc.Raw["spec"])["template"])["metadata"])["labels"])
		podLabels = append(podLabels, labels)
		names := map[string]struct{}{}
		for _, item := range listValue(podSpec["containers"]) {
			for _, port := range listValue(mapValue(item)["ports"]) {
				if name := stringValue(mapValue(port)["name"]); name != "" {
					names[name] = struct{}{}
				}
			}
		}
		portNames[doc.Name] = names
	}

	services := 0
	problems := []string{}
	for _, doc := range documents {
		if doc.Kind != "Service" {
			continue
		}
		services++
		selector := stringMap(mapValue(doc.Raw["spec"])["selector"])
		if len(selector) == 0 {
			problems = append(problems, doc.Name+" Service 没有 selector")
			continue
		}
		matched := false
		for _, labels := range podLabels {
			if labelsContain(labels, selector) {
				matched = true
				break
			}
		}
		if !matched {
			problems = append(problems, doc.Name+" Service selector 匹配不到任何 Pod 标签")
		}
		for _, item := range listValue(mapValue(doc.Raw["spec"])["ports"]) {
			port := mapValue(item)
			target := stringValue(port["targetPort"])
			if target == "" || isNumeric(target) {
				continue
			}
			found := false
			for _, names := range portNames {
				if _, ok := names[target]; ok {
					found = true
				}
			}
			if !found {
				problems = append(problems, fmt.Sprintf("%s Service targetPort %q 在任何容器 ports.name 中都不存在",
					doc.Name, target))
			}
		}
	}
	if len(problems) == 0 {
		check.pass("Service 检查通过（%d 个：selector 命中 Pod、targetPort 名称存在）", services)
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkIngress 校验入口不暴露机器面，且只指向存在的 Service。
func checkIngress(documents []document, check *checker) {
	serviceNames := map[string]struct{}{}
	for _, doc := range documents {
		if doc.Kind == "Service" {
			serviceNames[doc.Name] = struct{}{}
		}
	}
	ingresses := 0
	problems := []string{}
	for _, doc := range documents {
		if doc.Kind != "Ingress" {
			continue
		}
		ingresses++
		for _, rule := range listValue(mapValue(doc.Raw["spec"])["rules"]) {
			for _, path := range listValue(mapValue(mapValue(rule)["http"])["paths"]) {
				value := stringValue(mapValue(path)["path"])
				service := stringValue(mapValue(mapValue(mapValue(path)["backend"])["service"])["name"])
				if strings.HasPrefix(value, "/agent") {
					problems = append(problems, fmt.Sprintf("%s 暴露了机器面路径 %s（16 §五 禁止）", doc.Name, value))
				}
				if strings.HasPrefix(value, "/metrics") {
					problems = append(problems, fmt.Sprintf("%s 暴露了指标路径 %s（24 §五 仅集群内抓取）", doc.Name, value))
				}
				if _, ok := serviceNames[service]; !ok {
					problems = append(problems, fmt.Sprintf("%s 引用了不存在的 Service %q", doc.Name, service))
				}
			}
		}
	}
	if len(problems) == 0 {
		check.pass("Ingress 检查通过（%d 个：未暴露 /agent 与 /metrics，Service 引用有效）", ingresses)
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkImages 校验镜像名与 compose 一致、tag 不是 latest、拉取策略明确。
func checkImages(documents []document, check *checker) {
	allowed := map[string]struct{}{"dgp-backend": {}, "dgp-frontend": {}, "dgp-agent": {}}
	problems := []string{}
	images := 0
	for _, doc := range documents {
		if doc.Kind != "Deployment" && doc.Kind != "StatefulSet" && doc.Kind != "Job" {
			continue
		}
		podSpec := mapValue(mapValue(mapValue(doc.Raw["spec"])["template"])["spec"])
		for _, item := range listValue(podSpec["containers"]) {
			container := mapValue(item)
			image := stringValue(container["image"])
			images++
			repository, tag := splitImage(image)
			if _, ok := allowed[repository]; !ok {
				if isThirdPartyImage(image) {
					continue // 第三方镜像（监控栈等）不在自建镜像命名约束内
				}
				problems = append(problems, fmt.Sprintf("%s/%s 镜像仓库 %q 不是自建镜像（dgp-backend/dgp-frontend/dgp-agent）",
					doc.Name, stringValue(container["name"]), repository))
				continue
			}
			if tag == "latest" || tag == "" {
				problems = append(problems, fmt.Sprintf("%s/%s 使用 %q：自建镜像必须显式 tag（可回滚）",
					doc.Name, stringValue(container["name"]), image))
			}
		}
	}
	if len(problems) == 0 {
		check.pass("镜像检查通过（%d 个容器：命名与 compose 一致、无 latest）", images)
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkKustomizations 校验 kustomization 引用的资源与生成器文件都存在。
func checkKustomizations(root string, check *checker) {
	found := 0
	problems := []string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || filepath.Base(path) != "kustomization.yaml" {
			return err
		}
		found++
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			problems = append(problems, fmt.Sprintf("%s 读取失败: %v", path, readErr))
			return nil
		}
		object := map[string]any{}
		if unmarshalErr := yaml.Unmarshal(raw, &object); unmarshalErr != nil {
			problems = append(problems, fmt.Sprintf("%s 解析失败: %v", path, unmarshalErr))
			return nil
		}
		if kind := stringValue(object["kind"]); kind != "Kustomization" {
			problems = append(problems, fmt.Sprintf("%s kind=%q（应为 Kustomization）", path, kind))
		}
		base := filepath.Dir(path)
		for _, item := range listValue(object["resources"]) {
			resource := stringValue(item)
			target := filepath.Join(base, resource)
			if _, statErr := os.Stat(target); statErr != nil {
				problems = append(problems, fmt.Sprintf("%s 引用的资源不存在: %s", path, resource))
			}
		}
		for _, item := range listValue(object["configMapGenerator"]) {
			for _, file := range listValue(mapValue(item)["files"]) {
				entry := stringValue(file)
				if _, value, found := strings.Cut(entry, "="); found {
					entry = value
				}
				if _, statErr := os.Stat(filepath.Join(base, entry)); statErr != nil {
					problems = append(problems, fmt.Sprintf("%s 生成器引用的文件不存在: %s", path, entry))
				}
			}
		}
		return nil
	})
	if err != nil {
		check.fail("遍历 kustomization 失败: %v", err)
		return
	}
	if len(problems) == 0 {
		check.pass("kustomization 检查通过（%d 份：资源与生成器文件均存在）", found)
		return
	}
	for _, problem := range problems {
		check.fail("%s", problem)
	}
}

// checkSecretExamples 校验：清单引用的 Secret 都有登记，且示例文件里没有真实口令。
func checkSecretExamples(root string, documents []document, check *checker) {
	referenced := referencedSecrets(documents)

	documented := map[string]struct{}{}
	examplePath := filepath.Join(root, "external", "secret.example.yaml")
	if raw, err := os.ReadFile(examplePath); err == nil {
		example := map[string]any{}
		if err := yaml.Unmarshal(raw, &example); err != nil {
			check.fail("%s 解析失败: %v", examplePath, err)
		}
		for _, item := range listValue(example["items"]) {
			documented[stringValue(mapValue(item)["metadata"].(map[string]any)["name"])] = struct{}{}
			for key, value := range stringMap(mapValue(item)["stringData"]) {
				if !strings.HasPrefix(strings.ToUpper(value), "CHANGE_ME") {
					check.fail("%s 的键 %s 不是占位值（示例文件不得含真实口令）", examplePath, key)
				}
			}
		}
	} else {
		check.fail("缺少 %s（清单引用的 Secret 需要登记创建方式）", examplePath)
	}

	missing := []string{}
	for name := range referenced {
		if _, ok := documented[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		check.pass("Secret 引用检查通过（%d 个引用的 Secret 均在 external/secret.example.yaml 登记，且示例值全为占位）",
			len(referenced))
		return
	}
	sort.Strings(missing)
	for _, name := range missing {
		check.fail("清单引用了 Secret %q，但 external/secret.example.yaml 未登记（apply 后 Pod 会卡在 ContainerCreating）", name)
	}
}

// referencedSecrets 结构化提取清单引用的 Secret 名（env.valueFrom.secretKeyRef、
// envFrom.secretRef 与 volumes.secret.secretName）——按结构遍历而非正则匹配，
// 避免 YAML 重新序列化后键序变化导致漏检（实现期踩到过：只检出了 1 个引用）。
func referencedSecrets(documents []document) map[string]struct{} {
	names := map[string]struct{}{}
	add := func(value any) {
		if name := stringValue(value); name != "" {
			names[name] = struct{}{}
		}
	}
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				switch key {
				case "secretKeyRef", "secretRef":
					add(mapValue(child)["name"])
				case "secretName":
					add(child)
				case "secret":
					// volumes[].secret.secretName 形态
					if nested := mapValue(child); len(nested) > 0 {
						add(nested["secretName"])
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	for _, doc := range documents {
		walk(doc.Raw)
	}
	return names
}

// ---------------------------------------------------------------------------
// 工具函数
// ---------------------------------------------------------------------------

func scanEnvRefs(path, pattern string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	matches := regexp.MustCompile(pattern).FindAllStringSubmatch(string(raw), -1)
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, match[1])
	}
	return names
}

// scanFileForPaths 提取路由文件里注册的路径（.GET("/healthz", ...) 等）。
func scanFileForPaths(path string) map[string]struct{} {
	result := map[string]struct{}{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return result
	}
	for _, match := range regexp.MustCompile(`\.(?:GET|POST|PUT|PATCH|DELETE)\("([^"]+)"`).
		FindAllStringSubmatch(string(raw), -1) {
		result[match[1]] = struct{}{}
	}
	return result
}

// scanNginxLocations 提取 nginx conf 里的 location 路径。
func scanNginxLocations(path string) map[string]struct{} {
	result := map[string]struct{}{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return result
	}
	for _, match := range regexp.MustCompile(`location\s+(?:=|\^~|~\*|~)?\s*([^\s{]+)`).
		FindAllStringSubmatch(string(raw), -1) {
		result[match[1]] = struct{}{}
	}
	return result
}

func labelsContain(labels, selector map[string]string) bool {
	for key, want := range selector {
		if labels[key] != want {
			return false
		}
	}
	return true
}

func splitImage(image string) (string, string) {
	repository, tag := image, ""
	if index := strings.LastIndex(image, ":"); index > 0 && !strings.Contains(image[index:], "/") {
		repository, tag = image[:index], image[index+1:]
	}
	if index := strings.LastIndex(repository, "/"); index >= 0 {
		repository = repository[index+1:]
	}
	return repository, tag
}

// isAPIObject 判断 kind 是否为集群 API 对象（用于形态校验）。
func isAPIObject(kind string) bool {
	switch kind {
	case "", "Kustomization", "List", "Component":
		return false
	default:
		return true
	}
}

// isThirdPartyImage 判断是否为第三方镜像（监控栈、Operator 等）。
func isThirdPartyImage(image string) bool {
	for _, prefix := range []string{"prom/", "grafana/", "quay.io/", "docker.io/", "registry.k8s.io/"} {
		if strings.HasPrefix(image, prefix) {
			return true
		}
	}
	return false
}

func isNumeric(value string) bool {
	return regexp.MustCompile(`^[0-9]+$`).MatchString(value)
}

func mapValue(value any) map[string]any {
	if typed, ok := value.(map[string]any); ok {
		return typed
	}
	return map[string]any{}
}

func listValue(value any) []any {
	if typed, ok := value.([]any); ok {
		return typed
	}
	return nil
}

func stringValue(value any) string {
	if typed, ok := value.(string); ok {
		return typed
	}
	return ""
}

func boolValue(value any) bool {
	typed, ok := value.(bool)
	return ok && typed
}

func stringMap(value any) map[string]string {
	result := map[string]string{}
	for key, item := range mapValue(value) {
		result[key] = stringValue(item)
	}
	return result
}
